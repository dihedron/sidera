package std

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// ---- user ----

type userIn struct {
	Name       string     `sidera:"name,required" doc:"the name of the user"`
	State      string     `sidera:"state,enum=present|absent,default=present" doc:"present makes or changes it; absent removes it"`
	UID        *int       `sidera:"uid" doc:"its number (default: the one the host chooses)"`
	Group      string     `sidera:"group" doc:"primary group, by name or number (default: the one the host chooses)"`
	Groups     *[]string  `sidera:"groups" doc:"supplementary groups, which must exist"`
	Append     bool       `sidera:"append" doc:"keep the other supplementary groups of the user"`
	Shell      string     `sidera:"shell" doc:"its login shell (default: the host's)"`
	Home       sdk.Path   `sidera:"home" doc:"its home directory (default: the host's)"`
	Comment    *string    `sidera:"comment" doc:"the comment of its entry in /etc/passwd; an empty one removes it (default: none for a new user, unchanged for another)"`
	Password   sdk.Secret `sidera:"password_hash" doc:"the password as /etc/shadow has it, never in clear"`
	System     bool       `sidera:"system" doc:"make a system user"`
	CreateHome bool       `sidera:"create_home,default=true" doc:"make the home directory of a new user"`
	RemoveHome bool       `sidera:"remove_home" doc:"with state = \"absent\", remove the home directory too"`
}

type userOut struct {
	UID  int    `sidera:"uid,known_after_apply" doc:"-1 for a user that does not exist"`
	GID  int    `sidera:"gid,known_after_apply" doc:"the number of its primary group"`
	Home string `sidera:"home,known_after_apply" doc:"its home directory"`
}

type groupIn struct {
	Name   string `sidera:"name,required" doc:"the name of the group"`
	State  string `sidera:"state,enum=present|absent,default=present" doc:"present makes or changes it; absent removes it"`
	GID    *int   `sidera:"gid" doc:"its number (default: the one the host chooses)"`
	System bool   `sidera:"system" doc:"make a system group"`
}

type groupOut struct {
	GID int `sidera:"gid,known_after_apply" doc:"-1 for a group that does not exist"`
}

var accountPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,62}\$?$`)

// account checks the name of a user or a group, or a number.
func account(what, name string) error {
	if !accountPattern.MatchString(name) {
		return invalid("%s %q: want letters, digits, \"_\", \".\" and \"-\"", what, name)
	}
	return nil
}

// clean refuses what would break a line of /etc/passwd.
func clean(what, s string) error {
	if strings.ContainsAny(s, ":\n") || strings.HasPrefix(s, "-") {
		return invalid("%s %q: it cannot have a colon or a line break, or start with a dash", what, s)
	}
	return nil
}

// number is an optional number as the scriptlets take it: "" if the course
// gave none.
func number(p *int) (string, error) {
	if p == nil {
		return "", nil
	}
	if *p < 0 {
		return "", invalid("%d: a number cannot be negative", *p)
	}
	return strconv.Itoa(*p), nil
}

// userOps are the operations on local users and groups.
func userOps() []sdk.Operation {
	return []sdk.Operation{
		scripted("user", doc("user.user"), userScript, func(o *sdk.Output) (userOut, error) {
			return userOut{UID: id(o.Get("uid")), GID: id(o.Get("gid")), Home: o.Get("home")}, nil
		}),
		scripted("group", doc("user.group"), func(in groupIn) (sdk.Script, error) {
			gid, err := number(in.GID)
			if err == nil {
				err = account("name", in.Name)
			}
			return sdk.Script{Name: "group", Text: text("group"), Args: []string{in.Name, in.State, gid, flag(in.System)}}, err
		}, func(o *sdk.Output) (groupOut, error) { return groupOut{GID: id(o.Get("gid"))}, nil }),
		planned("authorized_keys", doc("user.authorized_keys"), userAuthorizedKeys),
	}
}

// id reads a user or group ID that a scriptlet reports; -1 if there is none,
// as for a user that is absent.
func id(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// userScript checks what the course asks of a user, as the values end up in
// /etc/passwd and /etc/shadow, where a colon or a newline would make another
// field or another user, and gives the scriptlet that does it. The hash of
// the password goes on standard input: arguments can be read by every user of
// the host. "-" for the groups means that the course says nothing about them.
func userScript(in userIn) (s sdk.Script, err error) {
	if err := account("name", in.Name); err != nil {
		return s, err
	}
	uid, err := number(in.UID)
	if err != nil {
		return s, err
	}
	if in.Group != "" {
		if err := account("group", in.Group); err != nil {
			return s, err
		}
	}
	groups := "-"
	if in.Groups != nil {
		for _, g := range *in.Groups {
			if err := account("groups", g); err != nil {
				return s, err
			}
		}
		groups = strings.Join(*in.Groups, " ")
	}
	comment := ""
	if in.Comment != nil {
		comment = *in.Comment
	}
	for what, v := range map[string]string{"shell": in.Shell, "home": string(in.Home), "comment": comment} {
		if err := clean(what, v); err != nil {
			return s, err
		}
	}
	if strings.ContainsAny(string(in.Password), ":\n") || in.Password != nil && !strings.HasPrefix(string(in.Password), "$") && !strings.HasPrefix(string(in.Password), "!") && string(in.Password) != "*" {
		return s, invalid("password_hash: it is not a hash of /etc/shadow, such as $6$...")
	}
	return sdk.Script{
		Name: "user", Text: text("keep_out", "user"), Stdin: []byte(string(in.Password) + "\n"),
		Args: []string{in.Name, in.State, uid, in.Group, groups, flag(in.Append), in.Shell, string(in.Home), comment,
			flag(in.System), flag(in.CreateHome), flag(in.RemoveHome), flag(in.Comment != nil)},
	}, nil
}

// ---- pkg ----

type packageIn struct {
	Name    string   `sidera:"name" doc:"the package, as the package manager names it"`
	Names   []string `sidera:"names" doc:"several packages, installed or removed in one transaction: instead of name"`
	State   string   `sidera:"state,enum=present|absent|latest,default=present" doc:"present installs it; latest also upgrades it to the newest version; absent removes it"`
	Version string   `sidera:"version" doc:"with name, the version to have; \"1.2\" accepts any build of it, such as 1.2-3"`
	Update  bool     `sidera:"update_cache" doc:"refresh the lists of packages before a change"`
}

type packageOut struct {
	Version  string            `sidera:"version,known_after_apply" doc:"with name, the version installed; empty if it is not"`
	Versions map[string]string `sidera:"versions,known_after_apply" doc:"the version of each package, by name"`
	Manager  string            `sidera:"manager" doc:"the package manager: apt, dnf, yum, apk, zypper or pacman; pkg, pkg_add or pkgin on the BSDs"`
}

// The % is OpenBSD's, for a branch of a package: jdk%21.
var packagePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._:~@%-]*$`)

// pkgOps is the operation on packages. The scriptlet finds the package
// manager of the host. A version can be asked for one package only, and the
// output version is empty for more than one, where versions has them all.
func pkgOps() []sdk.Operation {
	return []sdk.Operation{
		scripted("package", doc("pkg.package"), func(in packageIn) (sdk.Script, error) {
			names := in.Names
			if len(names) == 0 {
				names = []string{in.Name}
			}
			for _, n := range names {
				if !packagePattern.MatchString(n) {
					return sdk.Script{}, invalid("%q: it is not the name of a package", n)
				}
			}
			switch {
			case in.Name != "" && len(in.Names) > 0:
				return sdk.Script{}, invalid("give either name or names")
			case in.Version != "" && len(in.Names) > 0:
				return sdk.Script{}, invalid("version is for one package: name")
			case in.Version != "" && !packagePattern.MatchString(in.Version):
				return sdk.Script{}, invalid("version %q: it is not a version", in.Version)
			case in.Version != "" && in.State != "present":
				return sdk.Script{}, invalid("version is for state = \"present\"")
			}
			return sdk.Script{Name: "package", Text: text("package"), Args: append([]string{in.State, in.Version, flag(in.Update)}, names...)}, nil
		}, func(o *sdk.Output) (packageOut, error) {
			out := packageOut{Versions: map[string]string{}, Manager: o.Get("manager")}
			for l := range strings.Lines(o.Get("versions")) {
				name, version, _ := strings.Cut(strings.TrimSpace(l), " ")
				out.Versions[name] = version
				out.Version = version
			}
			if len(out.Versions) != 1 {
				out.Version = ""
			}
			return out, nil
		}),
	}
}

// ---- service ----

type serviceIn struct {
	Name    string `sidera:"name,required" doc:"the service"`
	State   string `sidera:"state,enum=unchanged|started|stopped,default=unchanged" doc:"started or stopped; unchanged leaves it as it is"`
	Enabled *bool  `sidera:"enabled" doc:"start it at boot (default: as it is)"`
	Masked  *bool  `sidera:"masked" doc:"true: nothing can start it, whether it exists or not, and it is disabled; false: undo that (systemd only; default: as it is)"`
	Reload  bool   `sidera:"daemon_reload" doc:"read the unit again if its file changed (systemd only)"`
}

type serviceOut struct {
	Backend string `sidera:"backend" doc:"systemd, openrc, sysv or runit"`
	Active  bool   `sidera:"active,known_after_apply" doc:"whether it is running"`
	Enabled bool   `sidera:"enabled,known_after_apply" doc:"whether it starts at boot"`
	Masked  bool   `sidera:"masked,known_after_apply" doc:"whether systemd refuses to start it"`
}

type serviceDoIn struct {
	Name string `sidera:"name,required" doc:"the service"`
}

type serviceDoOut struct {
	Backend string `sidera:"backend" doc:"systemd, openrc, sysv or runit"`
}

var servicePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@:\\-]*$`)

// serviceName checks the name of a service, which some init systems use as
// part of a path.
func serviceName(s string) error {
	if !servicePattern.MatchString(s) || strings.Contains(s, "..") {
		return invalid("name %q: it is not the name of a service", s)
	}
	return nil
}

// serviceOps are the operations on services: service brings one to a state,
// restart and reload act each time. The scriptlets find the init system of
// the host.
func serviceOps() []sdk.Operation {
	act := func(action string) sdk.Operation {
		return sdk.TargetOp[serviceDoIn, serviceDoOut]{
			Name: action, Doc: doc("service." + action),
			Apply: func(ctx sdk.Ctx, h sdk.Host, in serviceDoIn, _ sdk.Plan[serviceDoOut]) (serviceDoOut, error) {
				if err := serviceName(in.Name); err != nil {
					return serviceDoOut{}, err
				}
				o, err := do(ctx, h, sdk.Script{Name: "service_" + action, Text: text("change", "backend", "service_do"), Args: []string{"apply", in.Name, action}})
				if err != nil {
					return serviceDoOut{}, err
				}
				return serviceDoOut{Backend: o.Get("backend")}, nil
			},
		}
	}
	return []sdk.Operation{
		scripted("service", doc("service.service"), func(in serviceIn) (sdk.Script, error) {
			state, enabled, masked := in.State, "", ""
			if state == "unchanged" {
				state = ""
			}
			if in.Enabled != nil {
				enabled = strconv.FormatBool(*in.Enabled)
			}
			if in.Masked != nil {
				masked = strconv.FormatBool(*in.Masked)
				if *in.Masked && (state == "started" || enabled == "true") {
					return sdk.Script{}, invalid("a masked service can be neither started nor enabled")
				}
			}
			return sdk.Script{Name: "service", Text: text("backend", "service"), Args: []string{in.Name, state, enabled, flag(in.Reload), masked}}, serviceName(in.Name)
		}, func(o *sdk.Output) (serviceOut, error) {
			return serviceOut{Backend: o.Get("backend"), Active: o.Get("active") == "true", Enabled: o.Get("enabled") == "true", Masked: o.Get("masked") == "true"}, nil
		}),
		act("restart"),
		act("reload"),
	}
}

// ---- conn and system ----

type none struct{}

type pingOut struct {
	User      string `sidera:"user" doc:"who the operations run as"`
	LatencyMS int64  `sidera:"latency_ms" doc:"the time of the round trip, in milliseconds"`
}

// connOps is conn.ping, which does the least that proves that everything
// between the course and a host works.
func connOps() []sdk.Operation {
	return []sdk.Operation{
		query("ping", doc("conn.ping"), func(ctx sdk.Ctx, h sdk.Host, _ none) (pingOut, error) {
			start := time.Now()
			o, err := do(ctx, h, sdk.Script{Name: "ping", Text: "sr_emit out user \"$(id -un)\"\n"})
			if err != nil {
				return pingOut{}, err
			}
			return pingOut{User: o.Get("user"), LatencyMS: time.Since(start).Milliseconds()}, nil
		}),
	}
}

type hostnameIn struct {
	Name string `sidera:"name,required" doc:"the name to give the host"`
}

type rebootIn struct {
	Timeout time.Duration `sidera:"timeout,default=10m" doc:"how long the host may take to come back"`
}

type rebootOut struct {
	Seconds int `sidera:"seconds" doc:"how long it took"`
}

var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// systemOps are the operations on the host as a whole.
func systemOps() []sdk.Operation {
	return []sdk.Operation{
		scripted("hostname", doc("system.hostname"), func(in hostnameIn) (sdk.Script, error) {
			if !hostnamePattern.MatchString(in.Name) {
				return sdk.Script{}, invalid("name %q: it is not a host name", in.Name)
			}
			return sdk.Script{Name: "hostname", Text: text("hostname"), Args: []string{in.Name}}, nil
		}, func(*sdk.Output) (none, error) { return none{}, nil }),
		planned("sysctl", doc("system.sysctl"), systemSysctl),
		planned("mount", doc("system.mount"), systemMount),
		sdk.TargetOp[rebootIn, rebootOut]{
			Name: "reboot", Doc: doc("system.reboot"), RequiresBecome: true, Timeout: time.Hour, Apply: reboot,
		},
	}
}

// reboot waits for another boot ID: a host that answers may not have gone
// down yet.
func reboot(ctx sdk.Ctx, h sdk.Host, in rebootIn, _ sdk.Plan[rebootOut]) (rebootOut, error) {
	boot := func() (string, error) {
		one := ctx
		var cancel context.CancelFunc
		one.Context, cancel = context.WithTimeout(ctx.Context, 20*time.Second)
		defer cancel()
		o, err := do(one, h, sdk.Script{Name: "boot_id"})
		if err != nil {
			return "", err
		}
		return o.Get("id"), nil
	}
	start := time.Now()
	before, err := boot()
	if err != nil {
		return rebootOut{}, err
	}
	if before == "" {
		return rebootOut{}, sdk.Errorf("precondition", "the host does not say when it booted")
	}
	if _, err := do(ctx, h, sdk.Script{Name: "reboot"}); err != nil {
		return rebootOut{}, err
	}
	last := fmt.Errorf("it did not go down")
	for time.Since(start) < in.Timeout {
		select {
		case <-ctx.Done():
			return rebootOut{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		now, err := boot()
		if err == nil && now != before {
			return rebootOut{Seconds: int(time.Since(start).Seconds())}, nil
		}
		if err != nil {
			last = err
		}
	}
	return rebootOut{}, sdk.Errorf("timeout", "the host is not back after %s: %v", in.Timeout, last)
}

// ---- facts ----

type gatherIn struct {
	Subsets []string `sidera:"subsets,required" doc:"os, hardware, net, mounts, packages, services"`
}

type factsOut struct {
	OS       *osFacts          `sidera:"os" doc:"the system: family, id, version, kernel, architecture and host name"`
	Hardware *hardwareFacts    `sidera:"hardware" doc:"the number of CPUs and the memory"`
	Net      *netFacts         `sidera:"net" doc:"the FQDN and the addresses"`
	Mounts   []mountFacts      `sidera:"mounts" doc:"the mounted file systems: path, device, type, options (such as rw and nosuid), size and space available, in KiB"`
	Packages map[string]string `sidera:"packages" doc:"versions, by name"`
	Services map[string]string `sidera:"services" doc:"started or stopped, by name"`
}

type osFacts struct {
	Family   string `sidera:"family" doc:"debian, redhat, alpine, suse, arch, or the name of the kernel"`
	ID       string `sidera:"id" doc:"such as ubuntu"`
	Version  string `sidera:"version" doc:"such as 24.04"`
	Name     string `sidera:"name"`
	Kernel   string `sidera:"kernel"`
	Release  string `sidera:"release" doc:"of the kernel"`
	Arch     string `sidera:"arch"`
	Hostname string `sidera:"hostname"`
}

type hardwareFacts struct {
	CPUs     int `sidera:"cpus"`
	MemoryMB int `sidera:"memory_mb"`
}

type netFacts struct {
	FQDN      string         `sidera:"fqdn"`
	Addresses []addressFacts `sidera:"addresses" doc:"without the loopback ones"`
}

type addressFacts struct {
	Interface string `sidera:"interface"`
	Address   string `sidera:"address"`
	Prefix    int    `sidera:"prefix" doc:"0 if the host does not say"`
	Family    string `sidera:"family" doc:"ipv4 or ipv6"`
}

type mountFacts struct {
	Path        string   `sidera:"path"`
	Device      string   `sidera:"device"`
	Type        string   `sidera:"type"`
	Options     []string `sidera:"options"`
	SizeKB      int64    `sidera:"size_kb"`
	AvailableKB int64    `sidera:"available_kb"`
}

type getentIn struct {
	DB  string `sidera:"db,required,enum=passwd|group|hosts|services|protocols" doc:"the database to look in"`
	Key string `sidera:"key,required" doc:"the name or number to look up"`
}

type getentOut struct {
	Found  bool     `sidera:"found" doc:"whether there is an entry"`
	Fields []string `sidera:"fields" doc:"the fields of the entry, as getent prints them"`
}

var subsets = []string{"os", "hardware", "net", "mounts", "packages", "services"}

type toolsIn struct {
	Names []string `sidera:"names,required" doc:"the tools to look for: 1 to 64 names of commands, each declared by the module in TOOLS"`
}

// ToolsResult is what facts.tools returns.
type ToolsResult struct {
	Paths   map[string]string `sidera:"paths" doc:"each tool found, to what command -v prints for it: a path, or the name of a builtin"`
	Missing []string          `sidera:"missing" doc:"the tools not found, sorted"`
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,127}$`)

// CheckToolNames refuses what facts.tools does not look for: no names, more
// than 64, a name twice, or one that is not the name of a command.
func CheckToolNames(names []string) error {
	if len(names) == 0 || len(names) > 64 {
		return invalid("names: want 1 to 64 tools, got %d", len(names))
	}
	seen := map[string]bool{}
	for _, n := range names {
		if !toolName.MatchString(n) {
			return invalid("names: %q is not the name of a command", n)
		}
		if seen[n] {
			return invalid("names: %s is given twice", n)
		}
		seen[n] = true
	}
	return nil
}

// ToolsOut builds the output of facts.tools from what the feature test
// found; a path that is not one line of at most 4096 bytes, or a tool not
// asked for, is the host's lie (.specs/sidera-module-tools.md, T-TOOLS-05).
func ToolsOut(names []string, found map[string]string) (ToolsResult, error) {
	out := ToolsResult{Paths: map[string]string{}, Missing: []string{}}
	for n, p := range found {
		if !slices.Contains(names, n) {
			return ToolsResult{}, sdk.Errorf("protocol", "the host answered for %q, which was not asked for", n)
		}
		if p == "" || len(p) > 4096 || strings.ContainsAny(p, "\n\r") {
			return ToolsResult{}, sdk.Errorf("protocol", "the host answered for %s with a path that is not one line of at most 4096 bytes", n)
		}
		out.Paths[n] = p
	}
	for _, n := range names {
		if _, ok := found[n]; !ok {
			out.Missing = append(out.Missing, n)
		}
	}
	slices.Sort(out.Missing)
	return out, nil
}

// factsOps are the operations that only look at the host.
func factsOps() []sdk.Operation {
	return []sdk.Operation{
		query("gather", doc("facts.gather"), gather),
		query("tools", doc("facts.tools"), func(ctx sdk.Ctx, h sdk.Host, in toolsIn) (ToolsResult, error) {
			if err := CheckToolNames(in.Names); err != nil {
				return ToolsResult{}, err
			}
			found, err := h.Features(ctx, in.Names...)
			if err != nil {
				return ToolsResult{}, err
			}
			return ToolsOut(in.Names, found)
		}),
		query("getent", doc("facts.getent"), func(ctx sdk.Ctx, h sdk.Host, in getentIn) (getentOut, error) {
			if in.Key == "" || strings.HasPrefix(in.Key, "-") {
				return getentOut{}, invalid("key %q", in.Key)
			}
			o, err := do(ctx, h, sdk.Script{Name: "getent", Args: []string{in.DB, in.Key}})
			if err != nil {
				return getentOut{}, err
			}
			return getent(in.DB, o.Get("line")), nil
		}),
	}
}

// getent splits a line of a system database into its fields: at the colons in
// passwd and group, at blanks in the others. No line means that the entry is
// not there.
func getent(db, line string) getentOut {
	out := getentOut{Found: line != "", Fields: []string{}}
	if !out.Found {
		return out
	}
	if db == "passwd" || db == "group" {
		out.Fields = strings.Split(line, ":")
	} else {
		out.Fields = strings.Fields(line)
	}
	return out
}

// gather collects the facts of the subsets that the course names, in one
// round trip. An unknown subset is refused before the host is reached.
func gather(ctx sdk.Ctx, h sdk.Host, in gatherIn) (factsOut, error) {
	for _, s := range in.Subsets {
		if !slices.Contains(subsets, s) {
			return factsOut{}, invalid("subsets: unknown subset %q (%s)", s, strings.Join(subsets, ", "))
		}
	}
	o, err := do(ctx, h, sdk.Script{Name: "facts", Args: in.Subsets})
	if err != nil {
		return factsOut{}, err
	}
	return facts(in.Subsets, o.Get), nil
}

// facts reads the answers of the scriptlet; what a host words oddly is left
// out.
func facts(want []string, get func(string) string) factsOut {
	var out factsOut
	for _, s := range want {
		switch s {
		case "os":
			out.OS = osOf(get("uname"), get("os_release"))
		case "hardware":
			kb, _ := strconv.Atoi(get("memory_kb"))
			cpus, _ := strconv.Atoi(get("cpus"))
			out.Hardware = &hardwareFacts{CPUs: cpus, MemoryMB: kb / 1024}
		case "net":
			out.Net = &netFacts{FQDN: get("fqdn"), Addresses: addresses(get("addresses"))}
		case "mounts":
			out.Mounts = mounts(get("df"), get("mounts"), get("mount"))
		case "packages":
			out.Packages = pairs(get("packages"))
		case "services":
			out.Services = pairs(get("services"))
		}
	}
	return out
}

// osOf reads the output of uname and /etc/os-release, which may be empty. The
// family is that of the first name known among ID and ID_LIKE, in lower case,
// so that derived distributions fall with their parent; without one it is the
// kernel's name. The BSDs have no os-release: their version is the kernel's
// release up to the first -.
func osOf(uname, release string) *osFacts {
	u := append(strings.Split(uname, "\n"), "", "", "", "")
	f := &osFacts{Kernel: u[0], Release: u[1], Arch: u[2], Hostname: u[3], Name: u[0], ID: strings.ToLower(u[0])}
	like := ""
	for l := range strings.SplitSeq(release, "\n") {
		k, v, _ := strings.Cut(l, "=")
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			f.ID = v
		case "ID_LIKE":
			like = v
		case "VERSION_ID":
			f.Version = v
		case "PRETTY_NAME":
			f.Name = v
		}
	}
	families := map[string]string{"debian": "debian", "ubuntu": "debian", "rhel": "redhat", "fedora": "redhat", "centos": "redhat",
		"alpine": "alpine", "suse": "suse", "opensuse": "suse", "sles": "suse", "arch": "arch"}
	f.Family = strings.ToLower(f.Kernel)
	for _, id := range append([]string{f.ID}, strings.Fields(like)...) {
		if fam, ok := families[id]; ok {
			f.Family = fam
			break
		}
	}
	if f.Version == "" && strings.HasSuffix(f.Family, "bsd") {
		f.Version, _, _ = strings.Cut(f.Release, "-") // no os-release
	}
	return f
}

// addresses reads "ip -o addr": INDEX: INTERFACE FAMILY ADDRESS/PREFIX ...
func addresses(s string) []addressFacts {
	out := []addressFacts{}
	for l := range strings.SplitSeq(s, "\n") {
		w := strings.Fields(l)
		if len(w) < 4 {
			continue
		}
		a := addressFacts{Interface: strings.TrimSuffix(w[1], ":"), Address: w[3]}
		if p, err := netip.ParsePrefix(w[3]); err == nil {
			a.Address, a.Prefix = p.Addr().String(), p.Bits()
		}
		ip, err := netip.ParseAddr(a.Address)
		if err != nil || ip.IsLoopback() {
			continue
		}
		a.Family = "ipv6"
		if ip.Is4() {
			a.Family = "ipv4"
		}
		out = append(out, a)
	}
	return out
}

// mountPattern is a line of the BSDs' mount: "DEVICE on PATH type TYPE (OPTION,
// ...)", or "DEVICE on PATH (TYPE, OPTION, ...)".
var mountPattern = regexp.MustCompile(`^.* on (/.*?)(?: type (\S+))?(?: \((.*)\))?$`)

// mounts reads "df -kP" and, for the types and options, /proc/mounts or the
// answer of mount.
func mounts(df, proc, mount string) []mountFacts {
	known := map[string]mountFacts{}
	for l := range strings.SplitSeq(proc, "\n") {
		if w := strings.Fields(l); len(w) > 3 {
			known[strings.ReplaceAll(w[1], `\040`, " ")] = mountFacts{Type: w[2], Options: strings.Split(w[3], ",")}
		}
	}
	for l := range strings.SplitSeq(mount, "\n") {
		m := mountPattern.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		f, options := mountFacts{Type: m[2], Options: []string{"rw"}}, strings.Split(m[3], ", ")
		if f.Type == "" {
			f.Type, options = options[0], options[1:]
		}
		for _, o := range options {
			switch o {
			case "":
			case "read-only":
				f.Options[0] = "ro"
			default:
				f.Options = append(f.Options, o)
			}
		}
		known[m[1]] = f
	}
	out := []mountFacts{}
	for i, l := range strings.Split(df, "\n") {
		w := strings.Fields(l)
		if i == 0 || len(w) < 6 {
			continue
		}
		size, err1 := strconv.ParseInt(w[1], 10, 64)
		free, err2 := strconv.ParseInt(w[3], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		p := strings.Join(w[5:], " ")
		out = append(out, mountFacts{Path: p, Device: w[0], Type: known[p].Type, Options: append([]string{}, known[p].Options...), SizeKB: size, AvailableKB: free})
	}
	return out
}

// pairs reads lines of a name, a blank and a value.
func pairs(s string) map[string]string {
	out := map[string]string{}
	for l := range strings.SplitSeq(s, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			out[k] = v
		}
	}
	return out
}
