package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

func load(t *testing.T, src string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	if src != "" {
		if err := os.WriteFile(filepath.Join(dir, File), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Load(dir)
}

func cloud() *pluginv1.Schema {
	return &pluginv1.Schema{Fields: []*pluginv1.Field{
		{Name: "url", Type: kind(pluginv1.Kind_KIND_STRING), Required: true},
		{Name: "token", Type: kind(pluginv1.Kind_KIND_SECRET)},
		{Name: "verify", Type: kind(pluginv1.Kind_KIND_BOOL), Default: &pluginv1.Value{Kind: &pluginv1.Value_Bool{Bool: true}}},
		{Name: "ratio", Type: kind(pluginv1.Kind_KIND_FLOAT)},
		{Name: "labels", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_MAP, Elem: kind(pluginv1.Kind_KIND_STRING)}},
		{Name: "proxy", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{
			{Name: "password", Type: kind(pluginv1.Kind_KIND_SECRET)},
			{Name: "ports", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: kind(pluginv1.Kind_KIND_INT)}},
		}}}},
	}}
}

func TestDefaults(t *testing.T) {
	for _, src := range []string{"", "# nothing\n", "---\n"} {
		c, err := load(t, src)
		if err != nil {
			t.Fatal(err)
		}
		if c.Forks != 50 || c.Timeout != 4*time.Hour || c.OpTimeout != 10*time.Minute || c.SSH.ConnectTimeout != 15*time.Second || c.SSH.PostQuantum || c.Fleet != nil {
			t.Errorf("%+v", c)
		}
		if c.Sources(nil) != nil || !slices.Equal(c.Sources([]string{"x"}), []string{"x"}) {
			t.Error("sources")
		}
		for _, s := range c.Settings() {
			if s.Origin != "default" {
				t.Errorf("%+v", s)
			}
		}
	}
	c, _ := load(t, "")
	def := filepath.Join(c.root, DefaultFleet)
	if err := os.WriteFile(def, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.Sources(nil); !slices.Equal(got, []string{def}) {
		t.Errorf("%v", got)
	}
}

var full = testFile("full.yaml")

func TestLoad(t *testing.T) {
	c, err := load(t, full)
	if err != nil {
		t.Fatal(err)
	}
	if c.Forks != 8 || c.Timeout != time.Hour || c.SSH.User != "no" ||
		!slices.Equal(c.SSH.Identities, []string{"~/.ssh/deploy", filepath.Join(c.root, "keys/id")}) ||
		!slices.Equal(c.Sources(nil), []string{filepath.Join(c.root, "hosts/prod.star"), "plugin:cloud"}) {
		t.Errorf("%+v", c)
	}
	m, refs, err := c.Plugin("cloud", cloud())
	if err != nil || m.GetFields()["url"].GetString_() != "on" || refs["token"].String() != "env:TOKEN" || refs["proxy.password"].String() != "file:pw" {
		t.Errorf("%v, %v, %v", m, refs, err)
	}
	if m, _, err := c.Source("cloud", cloud()); err != nil || m.GetFields()["url"].GetString_() != "https://x" {
		t.Errorf("%v, %v", m, err)
	}
	if err := c.Check([]string{"std", "cloud"}); err != nil {
		t.Error(err)
	}
	if err := c.Check([]string{"std"}); err == nil || !strings.Contains(err.Error(), "yaml:10: plugins.cloud: the project has no such plugin") {
		t.Errorf("%v", err)
	}

	ss, err := c.Describe("cloud", cloud(), nil)
	if err == nil {
		t.Errorf("settings of a source that the plugin is not: %v", ss)
	}
	if ss, err = c.Describe("cloud", cloud(), cloud()); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, s := range append(c.Settings(), ss...) {
		lines = append(lines, s.Name+"="+s.Value+" "+s.Origin)
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{
		"forks=8 sidera.yaml:4", "op_timeout=10m0s default", "ssh.user=no sidera.yaml:7", "ssh.known_hosts=- default",
		"plugins.cloud.token=env:TOKEN sidera.yaml:12", "plugins.cloud.verify=true default", `plugins.cloud.labels={"a b": "1:30"} sidera.yaml:13`,
		"plugins.cloud.proxy.password=file:pw sidera.yaml:15", "plugins.cloud.proxy.ports=[80, 443] sidera.yaml:16", "sources.cloud.url=https://x sidera.yaml:18",
	} {
		if !strings.Contains(got+"\n", want+"\n") {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	m2, err := load(t, "modules:\n  urls:\n    github.com/a/b: git@github.com:a/b.git\n  timeout: 30s\n")
	if err != nil || m2.Modules.Timeout != 30*time.Second || m2.Modules.URLs["github.com/a/b"] != "git@github.com:a/b.git" {
		t.Errorf("modules: %+v, %v", m2, err)
	}
	if c.Modules.Timeout != 2*time.Minute || c.Modules.URLs != nil {
		t.Errorf("modules by default: %+v", c.Modules)
	}
	if c, err := load(t, "ssh: {post_quantum: require}"); err != nil || !c.SSH.PostQuantum {
		t.Errorf("post_quantum: %+v, %v", c, err)
	}
	if _, err := load(t, "ssh: {post_quantum: always}"); err == nil || !strings.Contains(err.Error(), "ssh.post_quantum") {
		t.Errorf("post_quantum: %v", err)
	}
	if c, err := load(t, "identity: {spiffe: 'unix:///run/a.sock', id: 'spiffe://a/b'}"); err != nil || c.Identity.Socket != "unix:///run/a.sock" || c.Identity.ID != "spiffe://a/b" {
		t.Errorf("identity: %+v, %v", c, err)
	}
	if !c.State.Migrate || c.State.Keep != 7*24*time.Hour || c.State.URL != "" || c.State.Key != nil {
		t.Errorf("state by default: %+v", c.State)
	}
	if c, err = load(t, "state: {url: postgres://u@db/s, key: file:keys/state, password: env:PW, migrate: false, keep: 1h}"); err != nil {
		t.Fatal(err)
	}
	if s := c.State; s.URL != "postgres://u@db/s" || s.Key.String() != "file:keys/state" || s.Password.String() != "env:PW" || s.Migrate || s.Keep != time.Hour {
		t.Errorf("state: %+v", s)
	}
	if m, _, err := (*Config)(nil).Plugin("x", &pluginv1.Schema{}); err != nil || len(m.GetFields()) != 0 {
		t.Errorf("no configuration: %v, %v", m, err)
	}
}

// The secrets of a source are the engine's setting: the plugin does not see
// them, and may not have one of that name.
func TestSourceSecrets(t *testing.T) {
	c, err := load(t, "sources:\n  cloud:\n    url: x\n    secrets: ['vault:kv/hosts/', 'env:HOST_']\n")
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err := c.Source("cloud", cloud()); err != nil || m.GetFields()["secrets"] != nil {
		t.Errorf("%v, %v", m, err)
	}
	got, err := c.SourceSecrets("cloud", cloud())
	if err != nil || !slices.Equal(got, []string{"vault:kv/hosts/", "env:HOST_"}) {
		t.Errorf("%v, %v", got, err)
	}
	ss, err := c.Describe("cloud", nil, cloud())
	if err != nil || !slices.Contains(ss, Setting{Name: "sources.cloud.secrets", Value: `["vault:kv/hosts/", "env:HOST_"]`, Origin: "sidera.yaml:4"}) {
		t.Errorf("%v, %v", ss, err)
	}
	mine := cloud()
	mine.Fields = append(mine.Fields, &pluginv1.Field{Name: "secrets"})
	if _, _, err := c.Source("cloud", mine); err == nil || !strings.Contains(err.Error(), "sidera's own") {
		t.Errorf("%v", err)
	}
	if got, err := (*Config)(nil).SourceSecrets("cloud", nil); got != nil || err != nil {
		t.Errorf("%v, %v", got, err)
	}
	if c, err = load(t, "sources:\n  cloud: {url: x, secrets: [[a]]}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Describe("cloud", nil, cloud()); err == nil {
		t.Error("a list in the list")
	}
}

func TestRefuses(t *testing.T) {
	for src, want := range map[string]string{
		"frks: 1":                    "yaml:1: frks: unknown setting; did you mean forks?",
		"pluggins: {}":               "did you mean plugins?",
		"zzzzzz: 1":                  "zzzzzz: unknown setting",
		"a: 1\nssh:\n  usr: x":       "unknown setting",
		"ssh:\n  usr: x":             "yaml:2: ssh.usr: unknown setting; did you mean user?",
		"ssh: x":                     "want settings",
		"forks: many":                "yaml:1: forks: want an integer, not \"many\"",
		"forks: 0":                   "forks 0 out of range",
		"forks: [1]":                 "want",
		"forks:":                     "it has no value",
		"timeout: 5":                 "yaml:1: timeout: invalid duration",
		"fleet: x":                   "fleet: want a list",
		"fleet: [a, [b]]":            "fleet[1]: want string",
		"forks: 1\nforks: 2":         "yaml:2: forks is set twice",
		"forks: &a 1":                "anchors and aliases",
		"fleet: &a [x]\nssh: *a":     "anchors and aliases",
		"forks: !!int 1":             "tags are not allowed",
		"forks: 1\n---\nforks: 2":    "more than one document",
		"- a":                        "want settings",
		"[a]: b":                     "yaml:1: ",
		"plugins: x":                 "under its name",
		"a: {":                       "yaml: ",
		"# \xff":                     "UTF-8",
		strings.Repeat("#", 1<<20+1): "larger than",
		"plugins:\n  cloud: {}":      "plugins.cloud: missing field url",
		"plugins:\n  cloud: {url: x, verify: yes}":              "want true or false, not \"yes\"",
		"plugins:\n  cloud: {url: x, ratio: .inf}":              "want a number",
		"plugins:\n  cloud: {url: x, labels: [a]}":              "want a mapping",
		"plugins:\n  cloud: {url: x, proxy: {ports: [x]}}":      "plugins.cloud.proxy.ports[0]: want an integer",
		"plugins:\n  cloud: {url: x, proxy: {prts: [x]}}":       "did you mean ports?",
		"modules:\n  urls: {github.com/a/b: http://x/y}":        "modules.urls: github.com/a/b: invalid repository URL",
		"modules:\n  urls: {github.com/a/b: 'https://u:p@x/y'}": "with a password",
		"modules:\n  urls: {x/y: https://x/y}":                  "modules.urls: invalid repository",
		"state: {key: vault:kv/x}":                              "state.key: want env:NAME or file:PATH",
		"state: {key: identity:x}":                              "state.key: want env:NAME or file:PATH",
		"identity: {spiffe: /run/a.sock}":                       "yaml: identity.spiffe",
		"identity: {id: 'spiffe://a/b'}":                        "identity.id needs identity.spiffe",
		"state: {keep: x}":                                      "invalid duration",
		"modules:\n  timeout: x":                                "invalid duration",
	} {
		c, err := load(t, src)
		if err == nil {
			_, _, err = c.Plugin("cloud", cloud())
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.60q: %v, want %s", src, err, want)
		}
	}
	// a secret written in the file is not repeated in the error
	c, err := load(t, "plugins:\n  cloud: {url: x, token: hunter2}")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.Plugin("cloud", cloud()); err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "never its value") {
		t.Errorf("%v", err)
	}
}

// FuzzLoad: the file is hand-written; whatever it holds, reading it gives
// settings or an error.
func FuzzLoad(f *testing.F) {
	f.Add([]byte(full))
	f.Add([]byte("ssh: {user: &a x}\n"))
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, src []byte) {
		if err := os.WriteFile(filepath.Join(dir, File), src, 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(dir)
		if err != nil {
			return
		}
		if c.Forks < 1 || c.Timeout <= 0 {
			t.Fatalf("%+v", c)
		}
		_, _, _ = c.Plugin("cloud", cloud())
	})
}

func TestCertificates(t *testing.T) {
	c, err := load(t, testFile("certificates.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rules := c.SSH.Certificates
	if len(rules) != 2 || rules[0].Signer.String() != "vault:ssh/sign/deploy" || rules[0].Hosts.String() != "group:linux and not host:old" || rules[0].TTL != 5*time.Minute ||
		rules[1].Hosts != nil || rules[1].TTL != 15*time.Minute {
		t.Errorf("%+v", rules)
	}
	for rule, want := range map[string]string{
		"{hosts: all}":                         "signer",
		"{signer: vault}":                      "ssh.certificates[0]: signer: want the backend of a plugin",
		"{signer: 'file:ca'}":                  "signer: want the backend of a plugin",
		"{signer: 'identity:x'}":               "signer: want the backend of a plugin",
		"{signer: 'vault:x', hosts: 'group:'}": "ssh.certificates[0]: hosts: ",
		"{signer: 'vault:x', hosts: ' '}":      "hosts: ",
		"{signer: 'vault:x', ttl: 1m}":         "ttl: 1m0s is out of range (2m to 24h)",
		"{signer: 'vault:x', ttl: 25h}":        "out of range",
		"{signer: 'vault:x', ttl: soon}":       "ttl",
		"{signer: 'vault:x', user: root}":      "unknown setting",
	} {
		if _, err := load(t, "ssh:\n  certificates: ["+rule+"]\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", rule, err, want)
		}
	}
}
