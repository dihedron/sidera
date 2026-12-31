// Package config reads sidera.yaml, the configuration of a project
// (spec §13): fleet sources, limits, the SSH transport and the settings
// of plugins. It decodes strictly: every value has the type its setting
// declares, and an unknown name is an error.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/identity"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// File is the name of the configuration file, in the project root.
const File = "sidera.yaml"

// DefaultFleet is the fleet read when none is named.
const DefaultFleet = "fleet.star"

// Config is the configuration of a project, with the defaults filled in.
type Config struct {
	Fleet     []string // sources; none: DefaultFleet, if it exists
	Forks     int
	Timeout   time.Duration // of a run
	OpTimeout time.Duration // of an operation that sets none
	SSH       SSH
	Identity  identity.SPIFFE // who vouches for a run (.specs/sidera-identity.md §3)
	Modules   Modules
	State     State

	root     string
	file     string
	doc      *yaml.Node // nil without a file
	settings []Setting
}

// SSH is the settings of the transport.
type SSH struct {
	User           string
	Identities     []string
	KnownHosts     []string
	ConnectTimeout time.Duration
	PostQuantum    bool // refuse a host without a post-quantum key exchange
	Certificates   []Certificate
}

// Certificate is a rule: the hosts to sign in to with an SSH certificate, and
// who signs it (.specs/sidera-identity.md §2).
type Certificate struct {
	Signer secret.Ref
	Hosts  fleet.Expr // nil: all
	TTL    time.Duration
}

// The limits of ssh.certificates.ttl: a new connection wants a minute left, and
// what is good for days is a key.
const (
	minCertificate = 2 * time.Minute
	maxCertificate = 24 * time.Hour
)

// Modules is where modules from Git come from (.specs/sidera-git-modules.md §6).
type Modules struct {
	URLs    map[string]string // HOST/OWNER/REPO -> URL
	Timeout time.Duration     // of one resolve or fetch
}

// State is where runs are recorded, so that they can be resumed
// (.specs/sidera-durability.md §5).
type State struct {
	URL      string      // none: nowhere
	Password *secret.Ref // of the database's user
	Key      *secret.Ref // seals the records
	Migrate  bool        // make and upgrade the tables
	Keep     time.Duration
}

// Setting is a value with where it came from.
type Setting struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Origin string `json:"origin"` // FILE:LINE or "default"
}

// The sections whose content the plugins declare.
const (
	plugins = "plugins"
	sources = "sources"
	// sourceSecrets is the setting of each source that is not the plugin's.
	sourceSecrets = "secrets"
)

func field(name string, t *pluginv1.Type, def *pluginv1.Value) *pluginv1.Field {
	return &pluginv1.Field{Name: name, Type: t, Default: def}
}

func kind(k pluginv1.Kind) *pluginv1.Type { return &pluginv1.Type{Kind: k} }

func text(s string) *pluginv1.Value {
	return &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: s}}
}

// Schema declares the engine's own settings.
func Schema() *pluginv1.Schema {
	str, duration := kind(pluginv1.Kind_KIND_STRING), kind(pluginv1.Kind_KIND_DURATION)
	list := &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: str}
	ssh := &pluginv1.Schema{Fields: []*pluginv1.Field{
		field("user", str, nil),
		field("identities", list, nil),
		field("known_hosts", list, nil),
		field("connect_timeout", duration, text("15s")),
		field("post_quantum", &pluginv1.Type{Kind: pluginv1.Kind_KIND_ENUM, Values: []string{"prefer", "require"}}, text("prefer")),
		field("certificates", &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{
			{Name: "signer", Type: str, Required: true},
			field("hosts", str, nil),
			field("ttl", duration, text("15m")),
		}}}}, nil),
	}}
	return &pluginv1.Schema{Fields: []*pluginv1.Field{
		field("fleet", list, nil),
		field("forks", kind(pluginv1.Kind_KIND_INT), &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: 50}}),
		field("timeout", duration, text("4h")),
		field("op_timeout", duration, text("10m")),
		field("ssh", &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: ssh}, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{}}}),
		field("identity", &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{
			field("spiffe", str, nil),
			field("id", str, nil),
		}}}, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{}}}),
		field("modules", &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{
			field("urls", &pluginv1.Type{Kind: pluginv1.Kind_KIND_MAP, Elem: str}, nil),
			field("timeout", duration, text("2m")),
		}}}, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{}}}),
		field("state", &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{
			field("url", str, nil),
			field("password", kind(pluginv1.Kind_KIND_SECRET), nil),
			field("key", kind(pluginv1.Kind_KIND_SECRET), nil),
			field("migrate", kind(pluginv1.Kind_KIND_BOOL), &pluginv1.Value{Kind: &pluginv1.Value_Bool{Bool: true}}),
			field("keep", duration, text("168h")),
		}}}, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{}}}),
	}}
}

// Load reads the configuration of the project in root; a project needs no
// file.
func Load(root string) (*Config, error) {
	c := &Config{root: root, file: filepath.Join(root, File)}
	src, err := read(c.file)
	if err != nil {
		return nil, err
	}
	if c.doc, err = lang.ParseSettings(c.file, src); err != nil {
		return nil, err
	}
	own := &yaml.Node{Kind: yaml.MappingNode, Line: 1}
	if c.doc != nil {
		for i := 0; i+1 < len(c.doc.Content); i += 2 {
			k, v := c.doc.Content[i], c.doc.Content[i+1]
			if k.Value != plugins && k.Value != sources {
				own.Content = append(own.Content, k, v)
				continue
			}
			if v.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%s:%d: %s: want the settings of each plugin under its name", c.file, v.Line, k.Value)
			}
		}
		// "pluggins" is not found by the schema, which lacks these two
		known := []string{plugins, sources}
		for _, f := range Schema().GetFields() {
			known = append(known, f.GetName())
		}
		for i := 0; i+1 < len(own.Content); i += 2 {
			if k := own.Content[i]; !slices.Contains(known, k.Value) {
				return nil, fmt.Errorf("%s:%d: %s", c.file, k.Line, lang.Unknown(k.Value, k.Value, known))
			}
		}
	}
	m, refs, err := lang.Settings(Schema(), own, c.file, "")
	if err != nil {
		return nil, err
	}
	if err := c.fill(m, refs); err != nil {
		return nil, err
	}
	c.settings = c.describe(Schema(), m, own, "", refs, "")
	return c, nil
}

// read reads the configuration of a project. Without a file it returns nil
// and no error: every setting has a default. The size is limited, as the file
// may come with a project of somebody else.
func read(file string) ([]byte, error) {
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	if fi.Size() > lang.MaxSettingsSize {
		return nil, fmt.Errorf("%s: larger than %d bytes", file, lang.MaxSettingsSize)
	}
	src, err := os.ReadFile(file) //nolint:gosec // the configuration of the project
	if err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	return src, nil
}

// fill checks the settings that the schema cannot check, such as ranges,
// durations and addresses of repositories, and puts them all in c. Relative
// paths are resolved from the directory of the configuration. The password
// and the key of the database must be built-in references, as a run is looked
// up in the database before any plugin starts.
func (c *Config) fill(m *pluginv1.Map, refs map[string]secret.Ref) error {
	f := m.GetFields()
	forks := f["forks"].GetInt()
	if forks < 1 || forks > 10000 {
		return fmt.Errorf("%s: forks %d out of range (1 to 10000)", c.file, forks)
	}
	ssh, mods := f["ssh"].GetMap().GetFields(), f["modules"].GetMap().GetFields()
	for repo, u := range mods["urls"].GetMap().GetFields() {
		if err := lang.CheckRepo(repo); err != nil {
			return fmt.Errorf("%s: modules.urls: %w", c.file, err)
		}
		if err := lang.CheckGitURL(u.GetString_()); err != nil {
			return fmt.Errorf("%s: modules.urls: %s: %w", c.file, repo, err)
		}
		if c.Modules.URLs == nil {
			c.Modules.URLs = map[string]string{}
		}
		c.Modules.URLs[repo] = u.GetString_()
	}
	state := f["state"].GetMap().GetFields()
	c.State = State{URL: state["url"].GetString_(), Migrate: state["migrate"].GetBool()}
	for name, to := range map[string]**secret.Ref{"state.password": &c.State.Password, "state.key": &c.State.Key} {
		r, ok := refs[name]
		if !ok {
			continue
		}
		if !secret.Local(r.Backend) {
			// a run is looked up before the plugins start
			return fmt.Errorf("%s: %s: want env:NAME or file:PATH, and no other reference", c.file, name)
		}
		*to = &r
	}
	id := f["identity"].GetMap().GetFields()
	c.Identity = identity.SPIFFE{Socket: id["spiffe"].GetString_(), ID: id["id"].GetString_()}
	if err := c.Identity.Check(); err != nil {
		return fmt.Errorf("%s: %w", c.file, err)
	}
	c.Fleet, c.Forks = texts(f["fleet"]), int(forks)
	c.SSH = SSH{User: ssh["user"].GetString_(), Identities: c.paths(texts(ssh["identities"])), KnownHosts: c.paths(texts(ssh["known_hosts"])), PostQuantum: ssh["post_quantum"].GetString_() == "require"}
	for _, d := range []struct {
		v  *pluginv1.Value
		to *time.Duration
	}{{f["timeout"], &c.Timeout}, {f["op_timeout"], &c.OpTimeout}, {ssh["connect_timeout"], &c.SSH.ConnectTimeout}, {mods["timeout"], &c.Modules.Timeout}, {state["keep"], &c.State.Keep}} {
		var err error
		if *d.to, err = lang.ParseDuration(d.v.GetString_()); err != nil {
			return fmt.Errorf("%s: %w", c.file, err)
		}
	}
	for i, r := range ssh["certificates"].GetList().GetItems() {
		rule, err := certificate(r.GetMap().GetFields())
		if err != nil {
			return fmt.Errorf("%s: ssh.certificates[%d]: %w", c.file, i, err)
		}
		c.SSH.Certificates = append(c.SSH.Certificates, rule)
	}
	for i, s := range c.Fleet {
		if !strings.HasPrefix(s, lang.PluginSource) {
			c.Fleet[i] = c.path(s)
		}
	}
	return nil
}

// certificate reads a rule of ssh.certificates.
func certificate(f map[string]*pluginv1.Value) (Certificate, error) {
	var out Certificate
	signer, err := secret.Parse(f["signer"].GetString_())
	if err != nil || secret.Builtin(signer.Backend) {
		return out, errors.New("signer: want the backend of a plugin and its path, such as vault:ssh/sign/deploy")
	}
	out.Signer = signer
	if h, ok := f["hosts"].GetKind().(*pluginv1.Value_String_); ok {
		if out.Hosts, err = fleet.Parse(h.String_); err != nil {
			return out, fmt.Errorf("hosts: %w", err)
		}
	}
	if out.TTL, err = lang.ParseDuration(f["ttl"].GetString_()); err != nil {
		return out, fmt.Errorf("ttl: %w", err)
	}
	if out.TTL < minCertificate || out.TTL > maxCertificate {
		return out, fmt.Errorf("ttl: %s is out of range (2m to 24h)", out.TTL)
	}
	return out, nil
}

// texts gives the strings of a list; nil when v is not a list.
func texts(v *pluginv1.Value) []string {
	var out []string
	for _, e := range v.GetList().GetItems() {
		out = append(out, e.GetString_())
	}
	return out
}

// path resolves a path of the file, relative to the project root.
func (c *Config) path(p string) string {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "~/") {
		return p
	}
	return filepath.Join(c.root, p)
}

// paths resolves each path in place, as path does.
func (c *Config) paths(ps []string) []string {
	for i, p := range ps {
		ps[i] = c.path(p)
	}
	return ps
}

// Sources is the fleet to load: the sources given on the command line,
// those of the file, or fleet.star if the project has one.
func (c *Config) Sources(given []string) []string {
	if len(given) > 0 {
		return given
	}
	if len(c.Fleet) > 0 {
		return c.Fleet
	}
	def := filepath.Join(c.root, DefaultFleet)
	if _, err := os.Stat(def); err != nil {
		return nil
	}
	return []string{def}
}

// section returns the settings of a plugin in a section; nil if there are none.
func (c *Config) section(name, plugin string) *yaml.Node {
	return get(get(c.doc, name), plugin)
}

// get gives the value of a key of a YAML mapping; nil when n is not a mapping
// or does not have the key, so that calls can be chained.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// Plugin is the settings of a plugin, read with the schema it declares. A nil
// Config has none.
func (c *Config) Plugin(name string, s *pluginv1.Schema) (*pluginv1.Map, map[string]secret.Ref, error) {
	if c == nil {
		c = &Config{}
	}
	return lang.Settings(s, c.section(plugins, name), c.file, plugins+"."+name)
}

// Source is the settings of a fleet plugin as a source.
func (c *Config) Source(name string, s *pluginv1.Schema) (*pluginv1.Map, map[string]secret.Ref, error) {
	if c == nil {
		c = &Config{}
	}
	n, _, err := c.source(name, s)
	if err != nil {
		return nil, nil, err
	}
	return lang.Settings(s, n, c.file, sources+"."+name)
}

// SourceSecrets are the secrets that a fleet plugin may give its hosts, from
// sources.NAME.secrets, which is a setting of the engine.
func (c *Config) SourceSecrets(name string, s *pluginv1.Schema) (secret.Prefixes, error) {
	if c == nil {
		return nil, nil
	}
	_, list, err := c.source(name, s)
	if err != nil || list == nil {
		return nil, err
	}
	at := fmt.Sprintf("%s:%d: %s.%s.%s", c.file, list.Line, sources, name, sourceSecrets)
	var out secret.Prefixes
	if list.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: want a list", at)
	}
	for _, e := range list.Content {
		if e.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s: want a list of the starts of secret references", at)
		}
		if err := secret.ParsePrefix(e.Value); err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		out = append(out, e.Value)
	}
	return out, nil
}

// source is the section of a fleet plugin without the engine's own setting,
// and that setting.
func (c *Config) source(name string, s *pluginv1.Schema) (settings, secrets *yaml.Node, err error) {
	if slices.ContainsFunc(s.GetFields(), func(f *pluginv1.Field) bool { return f.GetName() == sourceSecrets }) {
		return nil, nil, fmt.Errorf("plugin %s: its fleet source declares the setting %q, which is sidera's own", name, sourceSecrets)
	}
	n := c.section(sources, name)
	if secrets = get(n, sourceSecrets); secrets == nil {
		return n, nil, nil
	}
	own := *n
	own.Content = nil
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != sourceSecrets {
			own.Content = append(own.Content, n.Content[i], n.Content[i+1])
		}
	}
	return &own, secrets, nil
}

// Check says whether every plugin with settings is one of names.
func (c *Config) Check(names []string) error {
	for _, s := range []string{plugins, sources} {
		sec := get(c.doc, s)
		if sec == nil {
			continue
		}
		for i := 0; i+1 < len(sec.Content); i += 2 {
			if k := sec.Content[i]; !slices.Contains(names, k.Value) {
				return fmt.Errorf("%s:%d: %s: the project has no such plugin", c.file, k.Line, s+"."+k.Value)
			}
		}
	}
	return nil
}

// Settings lists the engine's settings in force.
func (c *Config) Settings() []Setting { return slices.Clone(c.settings) }

// Describe lists the settings of a plugin, read with its schemas; either may
// be nil. Secrets are shown as references.
func (c *Config) Describe(name string, config, source *pluginv1.Schema) ([]Setting, error) {
	if c == nil {
		c = &Config{}
	}
	var out []Setting
	for _, x := range []struct {
		section string
		schema  *pluginv1.Schema
	}{{plugins, config}, {sources, source}} {
		n := c.section(x.section, name)
		if x.section == sources {
			own, list, err := c.source(name, x.schema)
			if err != nil {
				return nil, err
			}
			if n = own; list != nil {
				allowed, err := c.SourceSecrets(name, x.schema)
				if err != nil {
					return nil, err
				}
				quoted := make([]string, len(allowed))
				for i, p := range allowed {
					quoted[i] = strconv.Quote(p)
				}
				out = append(out, Setting{Name: sources + "." + name + "." + sourceSecrets, Value: "[" + strings.Join(quoted, ", ") + "]", Origin: fmt.Sprintf("%s:%d", File, list.Line)})
			}
		}
		if x.schema == nil && n == nil {
			continue
		}
		at := x.section + "." + name
		m, refs, err := lang.Settings(x.schema, n, c.file, at)
		if err != nil {
			return nil, err
		}
		out = append(out, c.describe(x.schema, m, n, at+".", refs, "")...)
	}
	return out, nil
}

// describe lists the fields of a schema, records expanded, with the line of
// each; refs are the secrets, by path below the schema.
func (c *Config) describe(s *pluginv1.Schema, m *pluginv1.Map, n *yaml.Node, prefix string, refs map[string]secret.Ref, at string) []Setting {
	var out []Setting
	for _, f := range s.GetFields() {
		name, v := f.GetName(), m.GetFields()[f.GetName()]
		given := get(n, name)
		if f.GetType().GetKind() == pluginv1.Kind_KIND_RECORD {
			out = append(out, c.describe(f.GetType().GetRecord(), v.GetMap(), given, prefix+name+".", refs, at+name+".")...)
			continue
		}
		origin := "default"
		if given != nil {
			origin = fmt.Sprintf("%s:%d", File, given.Line)
		}
		value := show(v)
		if r, ok := refs[at+name]; ok {
			value = r.String()
		}
		out = append(out, Setting{Name: prefix + name, Value: value, Origin: origin})
	}
	return out
}

// show writes a value as config show prints it: a string at the top as it is,
// those inside lists and maps in quotes, the keys of a map sorted. What was
// not set is "-".
func show(v *pluginv1.Value) string {
	switch x := v.GetKind().(type) {
	case *pluginv1.Value_Bool:
		return strconv.FormatBool(x.Bool)
	case *pluginv1.Value_Int:
		return strconv.FormatInt(x.Int, 10)
	case *pluginv1.Value_Float:
		return strconv.FormatFloat(x.Float, 'g', -1, 64)
	case *pluginv1.Value_String_:
		return x.String_
	case *pluginv1.Value_Bytes:
		return strconv.Quote(string(x.Bytes))
	case *pluginv1.Value_List:
		items := make([]string, len(x.List.GetItems()))
		for i, e := range x.List.GetItems() {
			items[i] = inner(e)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case *pluginv1.Value_Map:
		var items []string
		for k, e := range x.Map.GetFields() {
			items = append(items, strconv.Quote(k)+": "+inner(e))
		}
		slices.Sort(items)
		return "{" + strings.Join(items, ", ") + "}"
	}
	return "-"
}

// inner is show within a list or a mapping.
func inner(v *pluginv1.Value) string {
	if s, ok := v.GetKind().(*pluginv1.Value_String_); ok {
		return strconv.Quote(s.String_)
	}
	return show(v)
}
