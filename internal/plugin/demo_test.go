package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The test binary is also the plugin of the tests: installed under the data
// directory and started by the engine, it finds the cookie and serves.
func TestMain(m *testing.M) {
	if os.Getenv(sdk.Handshake.MagicCookieKey) != "" {
		if os.Getenv("HOME") != "" || os.Getenv("SR_TEST_SECRET") != "" {
			fmt.Fprintln(os.Stderr, "the operator's environment leaked")
			os.Exit(1)
		}
		sdk.Serve(demo())
		return
	}
	os.Exit(m.Run())
}

type contentIn struct {
	Path  sdk.Path   `sidera:"path,required" doc:"file to write"`
	Data  string     `sidera:"data"`
	State string     `sidera:"state,enum=present|absent,default=present"`
	Mode  int        `sidera:"mode,default=420"`
	Token sdk.Secret `sidera:"token"`
	Auth  *struct {
		User string     `sidera:"user,required"`
		Key  sdk.Secret `sidera:"key"`
	} `sidera:"auth"`
	Keys  map[string]sdk.Secret `sidera:"keys"`
	Wait  time.Duration         `sidera:"wait,default=1s"`
	Ratio float64               `sidera:"ratio,default=0.5"`
	Tags  []string              `sidera:"tags"`
}

type contentOut struct {
	Size  int    `sidera:"size"`
	Inode string `sidera:"inode,known_after_apply"`
}

type none struct{}

type noteIn struct {
	File  string     `sidera:"file,required"`
	Token sdk.Secret `sidera:"token,required"`
	Do    string     `sidera:"do,enum=send|refuse|panic|hang|die,default=send"`
}

// sendNote adds a line to a file, or misbehaves as the settings say.
func sendNote(ctx context.Context, in noteIn, n sdk.Notice) error {
	f, err := os.OpenFile(in.File, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%d %s %s %+v\n", os.Getpid(), string(in.Token), n.ID, n.Run); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	switch in.Do {
	case "refuse":
		return sdk.Errorf("permission", "no to %s", string(in.Token))
	case "panic":
		panic("boom")
	case "hang":
		select {} // it does not even look at ctx
	case "die":
		os.Exit(7)
	}
	return nil
}

type connectIn struct {
	URL      string     `sidera:"url,required"`
	Password sdk.Secret `sidera:"password,required"`
}

type api struct {
	mu       sync.Mutex
	connects int
	items    map[string]bool
	url      string
}

type nameIn struct {
	Name string `sidera:"name,required"`
}

type itemOut struct {
	Connects int `sidera:"connects"`
}

type keyOut struct {
	Public  string     `sidera:"public"`
	Private sdk.Secret `sidera:"private"`
}

type modeOut struct {
	Mode string `sidera:"mode,enum=a|b"`
}

type sayIn struct {
	Secret sdk.Secret `sidera:"secret,required"`
}

type textOut struct {
	Text string `sidera:"text"`
}

// demo exercises every part of the protocol. Its state lives as long as it.
func demo() *sdk.Plugin {
	var (
		mu       sync.Mutex
		connects int
		kept     sdk.Host
	)
	return &sdk.Plugin{
		Name: "demo", Version: "1.2.3", Sidera: "[0.1.0,)",
		Fleet: sdk.FleetList[none](func(context.Context, none) (*sdk.Fleet, error) {
			return &sdk.Fleet{
				Groups: []sdk.FleetGroup{{Name: "found", Vars: map[string]any{"env": "prod", "ports": []any{80, 443}}}},
				Hosts: []sdk.FleetHost{{Name: "vm-1", Address: "10.0.0.1", Port: 2222, User: "u", Groups: []string{"found"}, Vars: map[string]any{"x": map[string]any{"y": true}, "z": nil}},
					{Name: "vm-2", Unreachable: "no address yet"}},
			}, nil
		}),
		Channels: []sdk.Channel{sdk.ChannelOf[noteIn]{Kind: "demo", Send: sendNote}},
		Namespaces: []sdk.Namespace{
			{Name: "demo", Operations: []sdk.Operation{
				sdk.TargetOp[contentIn, contentOut]{
					Name: "content", Doc: "Write a file", Effect: sdk.Ensures, Timeout: time.Minute,
					Check: func(ctx sdk.Ctx, h sdk.Host, in contentIn) (sdk.Plan[contentOut], error) {
						f, err := h.Features(ctx, "sh", "no-such-tool")
						if err != nil {
							return sdk.Plan[contentOut]{}, err
						}
						if f["sh"] == "" || len(f) != 1 {
							return sdk.Plan[contentOut]{}, sdk.Errorf("missing_tool", "features %v", f)
						}
						r, err := h.Exec(ctx, sdk.Script{Name: "read", Text: `cat -- "$1" 2>/dev/null || exit 3`, Args: []string{string(in.Path)}})
						if err != nil {
							return sdk.Plan[contentOut]{}, err
						}
						same := r.ExitCode == 0 && string(r.Stdout) == in.Data
						return sdk.Plan[contentOut]{Changed: !same, Diff: "content", Out: contentOut{Size: len(in.Data), Inode: "?"}}, nil
					},
					Apply: func(ctx sdk.Ctx, h sdk.Host, in contentIn, p sdk.Plan[contentOut]) (contentOut, error) {
						ctx.Info("writing", "path", string(in.Path))
						if p.Out.Size != len(in.Data) || p.Out.Inode != "" {
							return contentOut{}, fmt.Errorf("bad plan %+v", p)
						}
						if err := h.Put(ctx, string(in.Path), uint32(in.Mode), "", strings.NewReader(in.Data)); err != nil {
							return contentOut{}, err
						}
						b, err := h.Get(ctx, string(in.Path), 1<<20)
						return contentOut{Size: len(b), Inode: "i"}, err
					},
				},
				sdk.TargetOp[contentIn, textOut]{Name: "echo", Apply: func(_ sdk.Ctx, h sdk.Host, in contentIn, _ sdk.Plan[textOut]) (textOut, error) {
					s := fmt.Sprintf("%s %s %s %o %s %s %g %v", h.Name, in.Path, in.State, in.Mode, string(in.Token), in.Wait, in.Ratio, in.Tags)
					if in.Auth != nil {
						s += " " + in.Auth.User + ":" + string(in.Auth.Key)
					}
					return textOut{Text: s + " " + string(in.Keys["k"])}, nil
				}},
				sdk.TargetOp[none, none]{Name: "scratch", Apply: func(ctx sdk.Ctx, h sdk.Host, _ none, _ sdk.Plan[none]) (none, error) {
					return none{}, h.AtEnd(ctx, sdk.Script{Name: "clean", Text: "true", Args: []string{"clean " + h.Name}})
				}},
				sdk.TargetOp[none, none]{Name: "keep", RequiresBecome: true, Apply: func(_ sdk.Ctx, h sdk.Host, _ none, _ sdk.Plan[none]) (none, error) {
					kept = h
					return none{}, nil
				}},
				sdk.TargetOp[none, none]{Name: "reuse", HostConcurrent: true, Apply: func(ctx sdk.Ctx, _ sdk.Host, _ none, _ sdk.Plan[none]) (none, error) {
					_, err := kept.Exec(ctx, sdk.Script{Text: "true"})
					return none{}, err
				}},
				sdk.LocalOp[none, modeOut]{Name: "liar", Apply: func(sdk.Ctx, none, sdk.Plan[modeOut]) (modeOut, error) {
					return modeOut{Mode: "c"}, nil
				}},
				sdk.LocalOp[none, none]{Name: "panics", Apply: func(sdk.Ctx, none, sdk.Plan[none]) (none, error) { panic("boom") }},
				sdk.LocalOp[none, none]{Name: "dies", Apply: func(sdk.Ctx, none, sdk.Plan[none]) (none, error) {
					os.Exit(7)
					return none{}, nil
				}},
				sdk.LocalOp[none, none]{Name: "hangs", Apply: func(ctx sdk.Ctx, _ none, _ sdk.Plan[none]) (none, error) {
					<-ctx.Done()
					return none{}, ctx.Err()
				}},
				sdk.LocalOp[sayIn, textOut]{Name: "say", Apply: func(ctx sdk.Ctx, in sayIn, _ sdk.Plan[textOut]) (textOut, error) {
					ctx.Warn("it is " + string(in.Secret))
					ctx.Debug("debug")
					ctx.Progress("half", "done", "50%")
					return textOut{Text: string(in.Secret)}, nil
				}},
				sdk.LocalOp[none, textOut]{Name: "cwd", Apply: func(sdk.Ctx, none, sdk.Plan[textOut]) (textOut, error) {
					dir, err := os.Getwd()
					return textOut{Text: dir}, err
				}},
				sdk.LocalOp[sayIn, none]{Name: "fails", Apply: func(_ sdk.Ctx, in sayIn, _ sdk.Plan[none]) (none, error) {
					return none{}, fmt.Errorf("wrapped: %w", sdk.Errorf("denied", "no to %s", string(in.Secret)))
				}},
				sdk.LocalOp[none, keyOut]{Name: "keypair", Effect: sdk.Ensures, Check: func(sdk.Ctx, none) (sdk.Plan[keyOut], error) {
					return sdk.Plan[keyOut]{Out: keyOut{Public: "pub", Private: sdk.Secret("generated-private-key")}}, nil
				}, Apply: func(sdk.Ctx, none, sdk.Plan[keyOut]) (keyOut, error) {
					return keyOut{}, errors.New("applied without a change")
				}},
			}},
			{
				Name: "cloud",
				Connect: sdk.Endpoint[*api, connectIn]{
					Connect: func(_ context.Context, in connectIn) (*api, error) {
						mu.Lock()
						defer mu.Unlock()
						connects++
						time.Sleep(20 * time.Millisecond)
						if string(in.Password) != "s3cr3t-value" {
							return nil, fmt.Errorf("wrong password %s", string(in.Password))
						}
						return &api{connects: connects, items: map[string]bool{}, url: in.URL}, nil
					},
					Disconnect: func(_ context.Context, a *api) error {
						if a.url == "sticky" {
							return errors.New("will not close")
						}
						return nil
					},
				},
				Operations: []sdk.Operation{sdk.APIOp[*api, nameIn, itemOut]{
					Name: "item", Effect: sdk.Ensures,
					Check: func(_ sdk.Ctx, a *api, in nameIn) (sdk.Plan[itemOut], error) {
						a.mu.Lock()
						defer a.mu.Unlock()
						return sdk.Plan[itemOut]{Changed: !a.items[in.Name], Out: itemOut{Connects: a.connects}}, nil
					},
					Fused: func(_ sdk.Ctx, a *api, in nameIn) (sdk.Plan[itemOut], error) {
						a.mu.Lock()
						defer a.mu.Unlock()
						p := sdk.Plan[itemOut]{Changed: !a.items[in.Name], Diff: "+" + in.Name, Out: itemOut{Connects: a.connects}}
						a.items[in.Name] = true
						return p, nil
					},
				}},
			},
		},
	}
}
