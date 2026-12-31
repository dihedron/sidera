package worker

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/serve/attest"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// agent stands for a SPIRE agent: it asks the kernel who is calling, asks the
// worker what that process is, and gives a token whose subject is the voyage
// and the mode.
type agent struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	worker string
	sign   jose.Signer
}

// caller carries the process at the other end into the calls.
type caller struct {
	credentials.TransportCredentials
}

type called struct{ pid int }

func (called) AuthType() string { return "pid" }

func (caller) ServerHandshake(c net.Conn) (net.Conn, credentials.AuthInfo, error) {
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var cred *unix.Ucred
	var failed error
	err = raw.Control(func(fd uintptr) { cred, failed = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }) //nolint:gosec // a file descriptor fits
	if err := errors.Join(err, failed); err != nil {
		return nil, nil, err
	}
	return c, called{int(cred.Pid)}, nil
}

func (caller) Info() credentials.ProtocolInfo            { return credentials.ProtocolInfo{} }
func (c caller) Clone() credentials.TransportCredentials { return c }

func (a *agent) FetchJWTSVID(ctx context.Context, r *workload.JWTSVIDRequest) (*workload.JWTSVIDResponse, error) {
	p, _ := peer.FromContext(ctx)
	s, err := attest.Ask(ctx, a.worker, p.AuthInfo.(called).pid)
	if err != nil {
		return nil, err
	}
	if len(s) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	id := "spiffe://example.org/sidera/" + strings.TrimPrefix(s[1], "voyage:") + "/" + strings.TrimPrefix(s[2], "mode:")
	token, err := jwt.Signed(a.sign).Claims(jwt.Claims{Subject: id, Audience: r.GetAudience()}).Claims(map[string]any{"exp": 4102444800}).Serialize()
	return &workload.JWTSVIDResponse{Svids: []*workload.JWTSVID{{SpiffeId: id, Svid: token}}}, err
}

// identified gives the runs of w an identity.
func (w *world) identified() {
	w.t.Helper()
	dir, err := os.MkdirTemp("", "identity") //nolint:usetesting // the path of a socket has 108 bytes at most
	w.do(err)
	w.t.Cleanup(func() { _ = os.RemoveAll(dir) })
	a := &agent{worker: filepath.Join(dir, "worker")}
	l, err := attest.Listen(a.worker)
	w.do(err)
	w.t.Cleanup(func() { _ = l.Close() })
	w.o.Processes = &Processes{}
	go (&attest.Server{Of: w.o.Processes.Of, Log: w.o.Log, User: os.Getuid()}).Serve(l)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	w.do(err)
	a.sign, err = jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, nil)
	w.do(err)
	api, err := net.Listen("unix", filepath.Join(dir, "agent")) //nolint:noctx // closed with its server
	w.do(err)
	s := grpc.NewServer(grpc.Creds(caller{}))
	workload.RegisterSpiffeWorkloadAPIServer(s, a)
	go func() { _ = s.Serve(api) }()
	w.t.Cleanup(s.Stop)
	w.o.Agent = "unix://" + filepath.Join(dir, "agent")
}

// A run gets the token of its voyage and its mode, whatever its project says
// of an agent, and the token is in no event.
func TestIdentity(t *testing.T) {
	w := newWorld(t)
	w.identified()
	w.do(os.WriteFile(filepath.Join(w.dir, "sidera.yaml"), []byte("identity: {spiffe: 'unix:///nobody/has/this.sock'}\n"), 0o600))
	var mu sync.Mutex
	var subjects, tokens []string
	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var c jwt.Claims
		tok, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.ES256})
		if err == nil {
			err = tok.UnsafeClaimsWithoutVerification(&c)
		}
		if err != nil || !c.Audience.Contains("service") {
			t.Errorf("%+v, %v", c, err)
		}
		mu.Lock()
		defer mu.Unlock()
		subjects, tokens = append(subjects, c.Subject), append(tokens, raw)
	}))
	defer service.Close()
	project := w.project()
	v, err := w.s.AddVoyage(t.Context(), w.account, w.admin, store.Voyage{Name: "who", Project: project.Project, Fleet: project.Fleet, File: "who.star", Params: map[string]string{"url": service.URL}})
	w.do(err)
	w.work()
	for _, mode := range []string{store.Apply, store.Simulate} {
		id, err := w.s.Ask(t.Context(), w.account, w.admin, v, mode, nil)
		w.do(err)
		w.until(id, store.Succeeded)
		events, err := w.s.Events(t.Context(), w.account, w.admin, id, 0, 0, 1000)
		w.do(err)
		b, _ := json.Marshal(events)
		mu.Lock()
		for _, token := range tokens {
			if bytes.Contains(b, []byte(token)) {
				t.Error("the token is in the events")
			}
		}
		mu.Unlock()
	}
	want := []string{"spiffe://example.org/sidera/ops/who/apply", "spiffe://example.org/sidera/ops/who/simulate"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(subjects, want) {
		t.Errorf("%v", subjects)
	}
}

// project is the voyage of the world.
func (w *world) project() store.Voyage {
	w.t.Helper()
	v, err := w.s.VoyageOf(w.t.Context(), w.account, w.admin, w.voyage)
	w.do(err)
	return v
}

// A server without an agent refuses, and the project cannot name one.
func TestNoIdentity(t *testing.T) {
	w := newWorld(t)
	w.do(os.WriteFile(filepath.Join(w.dir, "sidera.yaml"), []byte("identity: {spiffe: 'unix:///nobody/has/this.sock'}\n"), 0o600))
	p := w.project()
	v, err := w.s.AddVoyage(t.Context(), w.account, w.admin, store.Voyage{Name: "who", Project: p.Project, Fleet: p.Fleet, File: "who.star", Params: map[string]string{"url": "http://127.0.0.1:1"}})
	w.do(err)
	w.work()
	id, err := w.s.Ask(t.Context(), w.account, w.admin, v, store.Simulate, nil)
	w.do(err)
	for {
		r, err := w.s.Run(t.Context(), w.account, w.admin, id)
		w.do(err)
		if r.EndedAt == nil {
			continue
		}
		if r.State != store.Failed || !strings.Contains(r.Message, "this server gives runs no identity") {
			t.Errorf("%+v", r)
		}
		return
	}
}

// Only the process that the worker started is the run: not a program that it
// starts, not another one, and not one that has ended.
func TestProcesses(t *testing.T) {
	p := &Processes{}
	j := &store.Job{ProjectName: "shop", Trigger: store.ByPerson, Groups: []string{"local/ops"}}
	j.Voyage, j.Mode, j.URL = "deploy", store.Apply, "https://example.org/shop.git"
	want := []string{"project:shop", "voyage:shop/deploy", "mode:apply", "approved:true", "trigger:person", "group:local/ops"}

	run := exec.Command("sh", "-c", "sleep 60 & echo $!; wait") //nolint:noctx // killed below
	run.SysProcAttr = &unix.SysProcAttr{Setpgid: true}
	out, err := run.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	p.add(run.Process, j)
	var child int
	if err := json.NewDecoder(out).Decode(&child); err != nil {
		t.Fatal(err)
	}
	if got := p.Of(run.Process.Pid); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	for what, pid := range map[string]int{"a child of the run": child, "another process": os.Getpid(), "none": 0} {
		if got := p.Of(pid); got != nil {
			t.Errorf("%s: %q", what, got)
		}
	}
	_ = unix.Kill(-run.Process.Pid, unix.SIGKILL)
	_ = run.Wait()
	if got := p.Of(run.Process.Pid); got != nil {
		t.Errorf("an ended run: %q", got)
	}
	p.remove(run.Process)
	if len(p.runs) != 0 {
		t.Errorf("%v", p.runs)
	}
	(*Processes)(nil).add(run.Process, j) // a server without identities
	(*Processes)(nil).remove(run.Process)
}

func TestApproved(t *testing.T) {
	id := int64(1)
	for name, c := range map[string]struct {
		url, fleetURL string
		fleet         *int64
		want          bool
	}{
		"a project from Git":             {url: "u", want: true},
		"a directory":                    {},
		"both from Git":                  {url: "u", fleetURL: "u", fleet: &id, want: true},
		"a fleet in a directory":         {url: "u", fleet: &id},
		"a directory and a fleet in Git": {fleetURL: "u", fleet: &id},
	} {
		j := &store.Job{URL: c.url, FleetURL: c.fleetURL}
		j.Fleet.Project = c.fleet
		if j.Approved() != c.want {
			t.Errorf("%s: %t", name, j.Approved())
		}
	}
}
