// Package fleet is the fleet object of the command line:
// sidera fleet show [HOST], with the merged variables of each host
// and the origin of each (spec §5).
package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/exitcode"
	inv "github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
)

// Stdout is where the commands print; tests replace it.
var Stdout io.Writer = os.Stdout

// Fleet groups the verbs on fleets.
type Fleet struct {
	Show Show `command:"show" description:"Print hosts, groups and merged variables, with the origin of each"`
}

// Show prints the fleet, or one host.
type Show struct {
	Fleet    []string `short:"f" long:"fleet" description:"Fleet file (Starlark, or data if it ends in .json), or plugin:NAME for a fleet plugin; repeatable, merged in order (default: those of sidera.yaml, or fleet.star in the project root)" value-name:"SOURCE"`
	Limit    string   `long:"limit" description:"Selection to narrow the hosts to" value-name:"EXPR"`
	MaxSteps uint64   `long:"max-steps" value-name:"N" description:"Step budget of each fleet file" default:"10000000"`
	Output   string   `long:"output" short:"o" description:"Rendering: plain or json" default:"plain" choice:"plain" choice:"json"`
	Args     struct {
		Host string `positional-arg-name:"HOST" description:"Show this host only"`
	} `positional-args:"yes"`
}

// Execute builds the fleet and prints it.
func (c *Show) Execute([]string) error {
	root, err := plugin.Root(".")
	if err != nil {
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	files := cfg.Sources(c.Fleet)
	if len(files) == 0 {
		return exitcode.With(exitcode.Usage, fmt.Errorf("no fleet: the project has no %s; name one with -i", config.DefaultFleet))
	}
	i, err := lang.LoadFleetSources(files, c.MaxSteps, func(b *inv.Builder, name string) error { return list(b, root, cfg, name) })
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if c.Limit != "" {
		if i, err = i.Limit(c.Limit); err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
	}
	hosts := i.Describe()
	if c.Args.Host != "" {
		k := slices.IndexFunc(hosts, func(h inv.HostView) bool { return h.Name == c.Args.Host })
		if k < 0 {
			return exitcode.With(exitcode.Failed, fmt.Errorf("no host %q in %s", c.Args.Host, strings.Join(base(files), ", ")))
		}
		hosts = hosts[k : k+1]
	}
	if c.Output == "json" {
		enc := json.NewEncoder(Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"groups": i.Groups(), "limit": i.LimitExpr(), "hosts": hosts})
	}
	var b strings.Builder
	if c.Args.Host == "" {
		fmt.Fprintf(&b, "%d hosts, groups: %s", len(hosts), strings.Join(i.Groups(), ", "))
		if l := i.LimitExpr(); l != "" {
			fmt.Fprintf(&b, ", limited to %s", l)
		}
		b.WriteString("\n\n")
	}
	for n, h := range hosts {
		if n > 0 {
			b.WriteByte('\n')
		}
		writeHost(&b, h)
	}
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// list starts the project's plugins to ask one of them for its hosts.
func list(b *inv.Builder, root string, cfg *config.Config, name string) error {
	ctx := context.Background()
	red := redact.New()
	plugins, err := plugin.Open(ctx, plugin.Options{Root: root, Config: cfg, Secret: secretResolver(root, cfg, red)})
	if err != nil {
		return redactErr(red, err)
	}
	defer plugins.Close()
	return redactErr(red, plugins.List(ctx, b, name))
}

// secretResolver reads the secrets of plugins' settings: built-in backends
// only, each masked before it is used.
func secretResolver(root string, cfg *config.Config, red *redact.Redactor) func(context.Context, secret.Ref) ([]byte, error) {
	run := &secret.Run{Builtin: secret.Resolver{Root: root, Token: cfg.Identity.Source()}, Protect: red.Add}
	return run.Settings
}

// redactErr masks the known secrets in the text of err, whose kind is lost.
func redactErr(red *redact.Redactor, err error) error {
	if err == nil {
		return nil
	}
	return errors.New(red.String(err.Error()))
}

// writeHost writes a line with the host and how it is reached, then one for
// each of its variables, sorted, with the file or the plugin that gave the
// value. What was not given is left out. Passwords are references, or masked
// already.
func writeHost(b *strings.Builder, h inv.HostView) {
	fmt.Fprintf(b, "%s", h.Name)
	if h.Address != "" && h.Address != h.Name {
		fmt.Fprintf(b, " %s", h.Address)
	}
	fmt.Fprintf(b, " port %d", h.Port)
	if h.User != "" {
		fmt.Fprintf(b, " user %s", h.User)
	}
	if h.Become != "" {
		fmt.Fprintf(b, " become %s", h.Become)
	}
	if h.Jump != "" {
		fmt.Fprintf(b, " jump %s", h.Jump)
	}
	if h.Password != "" {
		fmt.Fprintf(b, " password %s", h.Password)
	}
	if h.BecomePassword != "" {
		fmt.Fprintf(b, " become_password %s", h.BecomePassword)
	}
	if h.SSHKey != "" {
		fmt.Fprintf(b, " ssh_key %s", h.SSHKey)
	}
	if len(h.HostKeys) > 0 {
		fmt.Fprintf(b, " host_key %s", strings.Join(h.HostKeys, ","))
		if h.HostKeysFrom != "" {
			fmt.Fprintf(b, " from %s", h.HostKeysFrom)
		}
	}
	if len(h.Groups) > 0 {
		fmt.Fprintf(b, " groups %s", strings.Join(h.Groups, ","))
	}
	if h.Unreachable != "" {
		fmt.Fprintf(b, " unreachable: %s", h.Unreachable)
	}
	b.WriteByte('\n')
	keys := make([]string, 0, len(h.Vars))
	width := 0
	for k := range h.Vars {
		keys = append(keys, k)
		width = max(width, len(k))
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := h.Vars[k]
		val, _ := json.Marshal(v.Value) // plain data and references: always encodable
		fmt.Fprintf(b, "  %-*s = %s  (%s)\n", width, k, val, v.Origin)
	}
}

// base gives the last element of each path, for a short list of sources.
func base(files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = filepath.Base(f)
	}
	return out
}
