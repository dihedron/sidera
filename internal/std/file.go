package std

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// maxContent caps the content the file operations hold in memory.
const maxContent = 16 << 20

// state is what file_stat reports.
type state struct {
	Type         string // file, directory, link, other or absent
	Mode         string // octal, no leading zeros
	UID, GID     string
	Owner, Group string
	Size, MTime  int64
	Target, Sum  string
	Directory    string // why its directory cannot be changed: missing, or the user who may not
}

// absolute refuses a path of a host that does not start at its root: what a
// relative one means depends on the login.
func absolute(p sdk.Path) error {
	if !strings.HasPrefix(string(p), "/") {
		return invalid("%q: want an absolute path", p)
	}
	return nil
}

// look reports on a path; sum asks for the checksum of a file.
func look(ctx sdk.Ctx, h sdk.Host, p sdk.Path, sum bool) (state, error) {
	if err := absolute(p); err != nil {
		return state{}, err
	}
	o, err := do(ctx, h, sdk.Script{Name: "file_stat", Args: []string{string(p), flag(sum)}})
	if err != nil {
		return state{}, err
	}
	s := state{Type: o.Get("type"), Owner: o.Get("owner"), Group: o.Get("group"), Target: o.Get("target"), Sum: o.Get("sha256"), Directory: o.Get("directory")}
	if s.Type == "absent" {
		return s, nil
	}
	f := strings.Fields(o.Get("stat"))
	if len(f) != 4 {
		return s, fmt.Errorf("%s: cannot read its attributes: %q", p, o.Get("stat"))
	}
	s.Mode, s.UID, s.GID = f[0], f[1], f[2]
	if s.Size, err = strconv.ParseInt(f[3], 10, 64); err != nil {
		return s, fmt.Errorf("%s: cannot read its size: %w", p, err)
	}
	s.MTime, _ = strconv.ParseInt(o.Get("mtime"), 10, 64) // 0: the host cannot tell
	return s, nil
}

// regular refuses what is neither a file nor nothing. A link is not followed:
// the course should name the file that changes.
func (s state) regular(p sdk.Path) error {
	switch s.Type {
	case "file", "absent":
		return nil
	case "link":
		return sdk.Errorf("precondition", "%s is a symbolic link to %s: name the file itself", p, s.Target)
	}
	return sdk.Errorf("precondition", "%s is not a regular file (%s)", p, s.Type)
}

// place refuses a change that the directory of p does not allow, before anything
// is sent.
func (s state) place(p sdk.Path) error {
	dir := path.Dir(string(p))
	switch s.Directory {
	case "":
		return nil
	case "missing":
		return sdk.Errorf("precondition", "%s: there is no directory %s; file.directory makes it", p, dir)
	}
	return sdk.Errorf("permission", "%s: %s may not write in %s; it may need _become = True", p, s.Directory, dir)
}

var modePattern = regexp.MustCompile(`^0?[0-7]{3,4}$`)

// attributes are the permissions a course asks for; empty ones stay as they are.
type attributes struct{ mode, owner, group string }

// attrsOf checks the mode, the owner and the group that a course gives. The
// mode is kept without leading zeros, as the hosts report it, so that the two
// compare. The names go to chown on the host, so what it would read as an
// option or as two names is refused.
func attrsOf(mode, owner, group string) (attributes, error) {
	a := attributes{owner: owner, group: group}
	if mode != "" {
		if !modePattern.MatchString(mode) {
			return a, invalid("mode %q: want octal digits, such as \"0644\"", mode)
		}
		m, _ := strconv.ParseUint(mode, 8, 32) // the pattern allows octal digits only
		a.mode = strconv.FormatUint(m, 8)
	}
	for _, n := range []string{owner, group} {
		if strings.ContainsAny(n, ": \n") || strings.HasPrefix(n, "-") {
			return a, invalid("%q is not the name of a user or a group", n)
		}
	}
	return a, nil
}

// changes describes how s must change to have the attributes.
func (a attributes) changes(p sdk.Path, s state) string {
	var b strings.Builder
	if a.mode != "" && a.mode != s.Mode {
		fmt.Fprintf(&b, "%s: mode %04s -> %04s\n", p, s.Mode, a.mode)
	}
	if a.owner != "" && a.owner != s.Owner && a.owner != s.UID {
		fmt.Fprintf(&b, "%s: owner %s -> %s\n", p, s.Owner, a.owner)
	}
	if a.group != "" && a.group != s.Group && a.group != s.GID {
		fmt.Fprintf(&b, "%s: group %s -> %s\n", p, s.Group, a.group)
	}
	return b.String()
}

// chown is the owner as chown takes it; empty to leave it.
func (a attributes) chown() string {
	if a.group == "" {
		return a.owner
	}
	return a.owner + ":" + a.group
}

// over completes the attributes of a file that replaces s with those of s.
func (a attributes) over(s state, mode string) attributes {
	if s.Type == "file" {
		mode = s.Mode
		if a.owner == "" {
			a.owner = s.UID
		}
		if a.group == "" {
			a.group = s.GID
		}
	}
	if a.mode == "" {
		a.mode = mode
	}
	return a
}

func set(ctx sdk.Ctx, h sdk.Host, action string, p sdk.Path, args ...string) error {
	_, err := do(ctx, h, sdk.Script{Name: "file_set", Text: text("keep_out", "file_set"), Args: append([]string{action, string(p)}, args...)})
	return err
}

func checksum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type fileOut struct {
	Path   string `sidera:"path" doc:"the file"`
	SHA256 string `sidera:"sha256" doc:"of the content"`
}

// write plans and makes the replacement of a file by data. old is its content
// now, nil if it was not read; secret contents have no diff.
func write(ctx sdk.Ctx, h sdk.Host, p sdk.Path, s state, old, data []byte, a attributes, expect string, secret bool, validate []string) (sdk.Plan[fileOut], func(*fileOut) error, error) {
	if err := validator(validate); err != nil {
		return sdk.Plan[fileOut]{}, nil, err
	}
	sum := checksum(data)
	plan := sdk.Plan[fileOut]{Out: fileOut{Path: string(p), SHA256: sum}}
	if s.Type == "file" {
		plan.Diff = a.changes(p, s)
	}
	if s.Sum == sum {
		plan.Changed = plan.Diff != ""
		return plan, func(*fileOut) error { return set(ctx, h, "attrs", p, a.mode, a.chown()) }, nil
	}
	plan.Changed = true
	switch {
	case secret:
		plan.Diff += fmt.Sprintf("%s: new content, which is secret\n", p)
	case old == nil && s.Size > 0: // too large to be read for a diff
		plan.Diff += fmt.Sprintf("%s: %d bytes -> %d bytes\n", p, s.Size, len(data))
	default:
		plan.Diff += diff(string(p), old, data)
	}
	args := []string{}
	if len(validate) > 0 {
		plan.Diff += fmt.Sprintf("%s: judged first by: %s\n", p, strings.Join(validate, " "))
		args = append([]string{flag(secret)}, validate...)
	}
	if expect == "" { // what the diff shows is what is replaced
		if expect = s.Sum; s.Type == "absent" {
			expect = "absent"
		}
	}
	a = a.over(s, "644")
	return plan, func(*fileOut) error {
		if err := s.place(p); err != nil {
			return err
		}
		_, err := do(ctx, h, sdk.Script{Name: "file_write", Args: append([]string{string(p), a.mode, a.chown(), sum, expect}, args...), Stdin: data})
		return err
	}, nil
}

// validator refuses a validate that could not judge the new file.
func validator(argv []string) error {
	if len(argv) == 0 {
		return nil
	}
	if n := strings.Count(strings.Join(argv, "\n"), "{}"); n != 1 || strings.Contains(argv[0], "{}") {
		return invalid("validate: want a program and its arguments, one of which contains {}, the path of the new file")
	}
	return nil
}

// content reads the file of s; nil if there is none.
func content(ctx sdk.Ctx, h sdk.Host, p sdk.Path, s state) ([]byte, error) {
	if s.Type == "absent" {
		return nil, nil
	}
	if s.Size > maxContent {
		return nil, sdk.Errorf("too_large", "%s: larger than %d bytes", p, maxContent)
	}
	return h.Get(ctx, string(p), maxContent)
}

type contentIn struct {
	Path     sdk.Path   `sidera:"path,required" doc:"the file; its directory must exist"`
	Data     *string    `sidera:"data" doc:"its content, as text"`
	Secret   sdk.Secret `sidera:"secret_data" doc:"its content, as a secret: it is not shown in the diff"`
	Mode     string     `sidera:"mode" doc:"octal, such as \"0600\" (default: as it is; 0644 for a new file)"`
	Owner    string     `sidera:"owner" doc:"its owner, by name or number"`
	Group    string     `sidera:"group" doc:"its group, by name or number"`
	IfSHA256 string     `sidera:"if_sha256" doc:"replace it only if its content has this checksum"`
	Validate []string   `sidera:"validate" doc:"a program and its arguments, one of which contains {}, the path of the new file: unless it succeeds, the old file stays"`
}

type copyIn struct {
	Src      string   `sidera:"src,required,project_file" doc:"a file of the project"`
	Dest     sdk.Path `sidera:"dest,required" doc:"the file on the host; its directory must exist"`
	Mode     string   `sidera:"mode" doc:"octal, such as \"0600\" (default: as it is; 0644 for a new file)"`
	Owner    string   `sidera:"owner" doc:"its owner, by name or number"`
	Group    string   `sidera:"group" doc:"its group, by name or number"`
	Validate []string `sidera:"validate" doc:"a program and its arguments, one of which contains {}, the path of the new file: unless it succeeds, the old file stays; the file is then at most 16 MiB"`
}

type directoryIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the directory"`
	Mode    string   `sidera:"mode" doc:"octal (default: as it is; 0755 for a new directory)"`
	Owner   string   `sidera:"owner" doc:"its owner, by name or number"`
	Group   string   `sidera:"group" doc:"its group, by name or number"`
	Parents bool     `sidera:"parents" doc:"make the directories above it too"`
}

type attrsIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the path"`
	Mode    string   `sidera:"mode" doc:"octal, such as \"0600\"; with recurse, of files only"`
	DirMode string   `sidera:"dir_mode" doc:"with recurse, the mode of directories (default: as they are)"`
	Owner   string   `sidera:"owner" doc:"its owner, by name or number"`
	Group   string   `sidera:"group" doc:"its group, by name or number"`
	Recurse bool     `sidera:"recurse" doc:"a directory with everything in it, but for symbolic links and other file systems"`
}

type linkIn struct {
	Path   sdk.Path `sidera:"path,required" doc:"the symbolic link"`
	Target string   `sidera:"target,required" doc:"what it points to"`
	Force  bool     `sidera:"force" doc:"replace a file that is in its place"`
}

type absentIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the path to remove; nothing happens if there is none"`
	Recurse bool     `sidera:"recurse" doc:"remove a directory with everything in it"`
}

type pathOut struct {
	Path string `sidera:"path" doc:"the path on the host"`
}

type statIn struct {
	Path     sdk.Path `sidera:"path,required" doc:"the path"`
	Checksum bool     `sidera:"checksum" doc:"compute the SHA-256 of a file"`
}

type statOut struct {
	Exists bool   `sidera:"exists" doc:"whether there is anything at the path"`
	Type   string `sidera:"type" doc:"file, directory, link, other or absent"`
	Mode   string `sidera:"mode" doc:"octal, four digits"`
	Owner  string `sidera:"owner" doc:"the name of its owner"`
	Group  string `sidera:"group" doc:"the name of its group"`
	UID    int    `sidera:"uid" doc:"the number of its owner"`
	GID    int    `sidera:"gid" doc:"the number of its group"`
	Size   int64  `sidera:"size" doc:"in bytes"`
	MTime  string `sidera:"mtime" doc:"RFC 3339, in UTC; empty if the host cannot tell"`
	Target string `sidera:"target" doc:"of a symbolic link"`
	SHA256 string `sidera:"sha256" doc:"of a file, with checksum = True"`
}

type readIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the file"`
	MaxSize int      `sidera:"max_size,default=1048576" doc:"fail if it is larger, in bytes"`
}

type readOut struct {
	Data []byte `sidera:"data" doc:"the content, as bytes"`
	Text string `sidera:"text" doc:"the content as text; bytes that are not UTF-8 are replaced"`
	Size int    `sidera:"size" doc:"in bytes"`
}

type fetchIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the file on the host"`
	Dest    string   `sidera:"dest" doc:"where to write it on the controller (default: under the record of the run)"`
	MaxSize int      `sidera:"max_size,default=67108864" doc:"fail if it is larger, in bytes"`
}

type findIn struct {
	Root    sdk.Path `sidera:"root,required" doc:"the directory to search"`
	Glob    string   `sidera:"glob" doc:"pattern the names match, such as \"*.log\""`
	Type    string   `sidera:"type,enum=any|file|directory|link,default=file" doc:"the kind of path to list"`
	Days    int      `sidera:"older_than_days" doc:"last changed at least so many days ago"`
	MinSize int      `sidera:"min_size" doc:"at least so many bytes"`
}

type findOut struct {
	Paths []string `sidera:"paths" doc:"sorted"`
}

type tempdirIn struct {
	Keep bool `sidera:"keep" doc:"leave it there when the run ends"`
}

// fileOps are the operations on files of a host, those that edit text
// included.
func fileOps(e Env) []sdk.Operation {
	fetch := planned("fetch", "Copy a file of the host to the controller", e.fileFetch)
	fetch.ChangesController = true
	return append([]sdk.Operation{
		planned("content", "Write text to a file", fileContent),
		planned("copy", "Copy a file of the project to the host", e.fileCopy),
		planned("directory", "Make a directory", fileDirectory),
		planned("attrs", "Set the mode and the owner of a path", fileAttrs),
		planned("link", "Make a symbolic link", fileLink),
		planned("absent", "Remove a path", fileAbsent),
		query("stat", "Describe a path, without following a symbolic link", fileStat),
		query("read", "Read a file", func(ctx sdk.Ctx, h sdk.Host, in readIn) (readOut, error) {
			if err := absolute(in.Path); err != nil {
				return readOut{}, err
			}
			b, err := h.Get(ctx, string(in.Path), in.MaxSize)
			return readOut{Data: b, Text: string(b), Size: len(b)}, err
		}),
		fetch,
		query("find", "List the paths below a directory", fileFind),
		sdk.TargetOp[tempdirIn, pathOut]{
			Name: "tempdir", Doc: "Make a private directory, removed when the run ends", Apply: fileTempdir,
		},
		planned("unpack", "Unpack an archive of the project on the host", e.fileUnpack),
		planned("download", "Download a file to the host", fileDownload),
	}, editOps()...)
}

// fileContent plans file.content: the file at in.Path has the text, the mode
// and the owner. The old text is read for the diff only if it is small and
// the new one is not secret: a diff never shows a secret. With if_sha256 the
// call fails if somebody changed the file since the course read it.
func fileContent(ctx sdk.Ctx, h sdk.Host, in contentIn) (p sdk.Plan[fileOut], _ func(*fileOut) error, err error) {
	if (in.Data == nil) == (in.Secret == nil) {
		return p, nil, invalid("want either data or secret_data")
	}
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	data := []byte(in.Secret)
	if in.Data != nil {
		data = []byte(*in.Data)
	}
	if len(data) > maxContent {
		return p, nil, sdk.Errorf("too_large", "the content is larger than %d bytes; file.copy has no limit", maxContent)
	}
	s, err := look(ctx, h, in.Path, true)
	if err == nil {
		err = s.regular(in.Path)
	}
	if err != nil {
		return p, nil, err
	}
	if in.IfSHA256 != "" && s.Sum != in.IfSHA256 {
		return p, nil, sdk.Errorf("concurrent_modification", "%s has the checksum %q, not %s", in.Path, s.Sum, in.IfSHA256)
	}
	var old []byte
	if s.Size <= maxDiff && in.Data != nil && s.Sum != checksum(data) {
		if old, err = content(ctx, h, in.Path, s); err != nil {
			return p, nil, err
		}
	}
	return write(ctx, h, in.Path, s, old, data, a, in.IfSHA256, in.Data == nil, in.Validate)
}

// fileCopy plans file.copy. It compares checksums, so a file that is the same
// is not sent, and one that differs only in mode or owner has those set. With
// validate the file goes the way of file.content, which puts it where the
// command can check it first, and has that size limit; without, it is
// streamed and has none.
func (e Env) fileCopy(ctx sdk.Ctx, h sdk.Host, in copyIn) (p sdk.Plan[fileOut], _ func(*fileOut) error, err error) {
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	if err := validator(in.Validate); err != nil {
		return p, nil, err
	}
	src := e.local(in.Src)
	sum, size, err := localSum(src)
	if err != nil {
		return p, nil, err
	}
	if len(in.Validate) > 0 && size > maxContent {
		return p, nil, sdk.Errorf("too_large", "%s: with validate, a file is at most %d bytes", in.Src, maxContent)
	}
	s, err := look(ctx, h, in.Dest, true)
	if err == nil {
		err = s.regular(in.Dest)
	}
	if err != nil {
		return p, nil, err
	}
	p.Out = fileOut{Path: string(in.Dest), SHA256: sum}
	if s.Type == "file" {
		p.Diff = a.changes(in.Dest, s)
	}
	same := s.Sum == sum
	p.Changed = !same || p.Diff != ""
	if !same {
		p.Diff += fmt.Sprintf("%s: %d bytes -> %d bytes of %s\n", in.Dest, s.Size, size, in.Src)
	}
	if !same && len(in.Validate) > 0 {
		data, err := os.ReadFile(src) //nolint:gosec // the course names its files
		if err != nil {
			return p, nil, sdk.Errorf("local_file", "%v", err)
		}
		return write(ctx, h, in.Dest, s, nil, data, a, "", false, in.Validate)
	}
	return p, func(*fileOut) error {
		if same {
			return set(ctx, h, "attrs", in.Dest, a.mode, a.chown())
		}
		if err := s.place(in.Dest); err != nil {
			return err
		}
		return put(ctx, h, src, string(in.Dest), a.over(s, "644"))
	}, nil
}

// localSum is the SHA-256 and the size of a file of the controller, read as a
// stream.
func localSum(file string) (string, int64, error) {
	f, err := os.Open(file) //nolint:gosec // the course names its files
	if err != nil {
		return "", 0, sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = f.Close() }()
	s := sha256.New()
	n, err := io.Copy(s, f)
	if err != nil {
		return "", 0, sdk.Errorf("local_file", "%v", err)
	}
	return hex.EncodeToString(s.Sum(nil)), n, nil
}

// put sends the file src of the controller to dest on the host, with its mode
// and owner. The engine replaces dest in one step, at the end.
func put(ctx sdk.Ctx, h sdk.Host, src, dest string, a attributes) error {
	f, err := os.Open(src) //nolint:gosec // the course names its files
	if err != nil {
		return sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = f.Close() }()
	mode, err := strconv.ParseUint(a.mode, 8, 32)
	if err != nil {
		return err
	}
	return h.Put(ctx, dest, uint32(mode), a.chown(), f)
}

// fileDirectory plans file.directory: the directory is there, with its mode
// and owner. Anything else at that path is refused, never replaced. The
// directory above must be safe to write in, unless parents makes it too.
func fileDirectory(ctx sdk.Ctx, h sdk.Host, in directoryIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	p.Out.Path = string(in.Path)
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	s, err := look(ctx, h, in.Path, false)
	if err != nil {
		return p, nil, err
	}
	switch s.Type {
	case "directory":
		p.Diff = a.changes(in.Path, s)
	case "absent":
		p.Diff = fmt.Sprintf("%s: new directory\n", in.Path)
	default:
		return p, nil, sdk.Errorf("precondition", "%s is not a directory (%s)", in.Path, s.Type)
	}
	p.Changed = p.Diff != ""
	return p, func(*pathOut) error {
		if s.Type == "absent" && (!in.Parents || s.Directory != "missing") {
			if err := s.place(in.Path); err != nil {
				return err
			}
		}
		return set(ctx, h, "directory", in.Path, a.mode, a.chown(), flag(in.Parents))
	}, nil
}

// fileAttrs plans file.attrs: the mode and the owner of a file or of a
// directory that is there; with recurse, of all that is below it. A symbolic
// link is refused, as it would change what the link leads to.
func fileAttrs(ctx sdk.Ctx, h sdk.Host, in attrsIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	p.Out.Path = string(in.Path)
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	dirs, err := attrsOf(in.DirMode, "", "")
	if err != nil {
		return p, nil, err
	}
	if in.DirMode != "" && !in.Recurse {
		return p, nil, invalid("dir_mode goes with recurse = True; mode is the mode of one directory")
	}
	s, err := look(ctx, h, in.Path, false)
	if err != nil {
		return p, nil, err
	}
	if s.Type == "absent" || s.Type == "link" {
		return p, nil, sdk.Errorf("precondition", "%s: want a file or a directory, found %s", in.Path, s.Type)
	}
	if in.Recurse && s.Type == "directory" {
		return treeAttrs(ctx, h, in.Path, a, dirs.mode)
	}
	p.Diff = a.changes(in.Path, s)
	p.Changed = p.Diff != ""
	return p, func(*pathOut) error { return set(ctx, h, "attrs", in.Path, a.mode, a.chown()) }, nil
}

// treeAttrs is fileAttrs of a directory and what is in it.
func treeAttrs(ctx sdk.Ctx, h sdk.Host, root sdk.Path, a attributes, dirMode string) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	p.Out.Path = string(root)
	run := func(action string) (*sdk.Output, error) {
		return do(ctx, h, sdk.Script{Name: "file_tree", Args: []string{action, string(root), a.mode, dirMode, a.owner, a.group}})
	}
	o, err := run("look")
	if err != nil {
		return p, nil, err
	}
	paths := strings.Split(strings.TrimSpace(o.Get("paths")), "\n")
	n, err := strconv.Atoi(paths[len(paths)-1])
	if err != nil {
		return p, nil, sdk.Errorf("error", "%s: cannot read the whole tree: %s", root, strings.TrimSpace(string(o.Stderr)))
	}
	if p.Changed = n > 0; p.Changed {
		p.Diff = treeDiff(root, n, paths[:len(paths)-1], a, dirMode)
	}
	return p, func(*pathOut) error { _, err := run("set"); return err }, nil
}

// treeDiff names what is asked for, and the first of the n paths that differ.
func treeDiff(root sdk.Path, n int, paths []string, a attributes, dirMode string) string {
	var want []string
	for _, w := range []struct{ name, value, format string }{
		{"mode", a.mode, "%04s"}, {"dir_mode", dirMode, "%04s"}, {"owner", a.owner, "%s"}, {"group", a.group, "%s"},
	} {
		if w.value != "" {
			want = append(want, w.name+" "+fmt.Sprintf(w.format, w.value))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: paths that differ from %s: %d\n", root, strings.Join(want, ", "), n)
	for _, f := range paths {
		fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(f, "\x01", `\n`))
	}
	if more := n - len(paths); more > 0 {
		fmt.Fprintf(&b, "  and %d more\n", more)
	}
	return b.String()
}

// fileLink plans file.link: a symbolic link to in.Target, which need not
// exist. A link to another place is replaced; a file only with force, and a
// directory never.
func fileLink(ctx sdk.Ctx, h sdk.Host, in linkIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	p.Out.Path = string(in.Path)
	s, err := look(ctx, h, in.Path, false)
	switch {
	case err != nil:
		return p, nil, err
	case in.Target == "":
		return p, nil, invalid("target: no path")
	case s.Type == "directory" || s.Type == "other" || s.Type == "file" && !in.Force:
		return p, nil, sdk.Errorf("precondition", "%s exists and is not a link (%s)", in.Path, s.Type)
	}
	if p.Changed = s.Type != "link" || s.Target != in.Target; p.Changed {
		was := s.Target
		if s.Type != "link" {
			was = s.Type
		}
		p.Diff = fmt.Sprintf("%s: link %s -> %s\n", in.Path, was, in.Target)
	}
	return p, func(*pathOut) error {
		if err := s.place(in.Path); err != nil {
			return err
		}
		return set(ctx, h, "link", in.Path, in.Target)
	}, nil
}

// fileAbsent plans file.absent: nothing is at the path. The root directory is
// refused here, and a directory that is not empty is refused on the host
// unless recurse is set.
func fileAbsent(ctx sdk.Ctx, h sdk.Host, in absentIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	p.Out.Path = string(in.Path)
	if in.Path == "/" {
		return p, nil, invalid("the root directory cannot be removed")
	}
	s, err := look(ctx, h, in.Path, false)
	if err != nil {
		return p, nil, err
	}
	if p.Changed = s.Type != "absent"; p.Changed {
		p.Diff = fmt.Sprintf("%s: %s -> absent\n", in.Path, s.Type)
	}
	return p, func(*pathOut) error {
		if err := s.place(in.Path); err != nil {
			return err
		}
		return set(ctx, h, "absent", in.Path, flag(in.Recurse))
	}, nil
}

// fileStat describes what is at a path, a link and not what it leads to.
// Nothing there is an answer, not an error.
func fileStat(ctx sdk.Ctx, h sdk.Host, in statIn) (statOut, error) {
	s, err := look(ctx, h, in.Path, in.Checksum)
	if err != nil || s.Type == "absent" {
		return statOut{Type: s.Type}, err
	}
	out := statOut{Exists: true, Type: s.Type, Mode: fmt.Sprintf("%04s", s.Mode), Owner: s.Owner, Group: s.Group, Size: s.Size, Target: s.Target, SHA256: s.Sum}
	var e1, e2 error
	out.UID, e1 = strconv.Atoi(s.UID)
	out.GID, e2 = strconv.Atoi(s.GID)
	if s.MTime > 0 {
		out.MTime = time.Unix(s.MTime, 0).UTC().Format(time.RFC3339)
	}
	return out, errors.Join(e1, e2)
}

// fileFetch plans file.fetch: a copy of a file of the host is on the
// controller, at in.Dest or, without it, in the record of the run, below the
// name of the host. The path comes from the course, and is cleaned so that it
// cannot leave that directory. The copy is for its owner only, as the file
// may hold anything.
func (e Env) fileFetch(ctx sdk.Ctx, h sdk.Host, in fetchIn) (p sdk.Plan[fileOut], _ func(*fileOut) error, err error) {
	if err := absolute(in.Path); err != nil {
		return p, nil, err
	}
	dest := in.Dest
	switch {
	case dest != "":
		dest = e.local(dest)
	case e.RunDir == "":
		return p, nil, invalid("dest: there is no run record to write in")
	default:
		// the path of the host goes below the directory, whatever it holds
		dest = filepath.Join(e.RunDir, "fetch", h.Name, filepath.FromSlash(path.Clean("/"+string(in.Path))))
	}
	b, err := h.Get(ctx, string(in.Path), in.MaxSize)
	if err != nil {
		return p, nil, err
	}
	p.Out = fileOut{Path: dest, SHA256: checksum(b)}
	old, err := os.ReadFile(dest) //nolint:gosec // the course names its files
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, nil, sdk.Errorf("local_file", "%v", err)
	}
	if p.Changed = err != nil || !bytes.Equal(old, b); p.Changed {
		p.Diff = fmt.Sprintf("%s on the controller: %d bytes -> %d bytes\n", dest, len(old), len(b))
	}
	return p, func(*fileOut) error {
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return sdk.Errorf("local_file", "%v", err)
		}
		if err := os.WriteFile(dest, b, 0o600); err != nil {
			return sdk.Errorf("local_file", "%v", err)
		}
		return nil
	}, nil
}

// fileFind lists the paths below a directory that match, sorted. The host
// separates them with NUL, as a name may hold a newline. A list too long to
// come back whole is an error: part of it would look like all of it.
func fileFind(ctx sdk.Ctx, h sdk.Host, in findIn) (findOut, error) {
	if in.Days < 0 || in.MinSize < 0 {
		return findOut{}, invalid("older_than_days and min_size cannot be negative")
	}
	if err := absolute(in.Root); err != nil {
		return findOut{}, err
	}
	o, err := do(ctx, h, sdk.Script{Name: "file_find", Args: []string{string(in.Root), in.Type, in.Glob, strconv.Itoa(in.Days), strconv.Itoa(in.MinSize)}})
	if err != nil {
		return findOut{}, err
	}
	if o.Truncated {
		return findOut{}, sdk.Errorf("too_large", "%s: too many paths; narrow the search", in.Root)
	}
	out := findOut{Paths: []string{}}
	for p := range strings.SplitSeq(string(o.Stdout), "\x00") {
		if p != "" {
			out.Paths = append(out.Paths, p)
		}
	}
	slices.Sort(out.Paths)
	return out, nil
}

// fileTempdir makes a directory for the login user only, and unless keep is
// set registers its removal for the end of the run before it makes it.
func fileTempdir(ctx sdk.Ctx, h sdk.Host, in tempdirIn, _ sdk.Plan[pathOut]) (pathOut, error) {
	dir := tempdir(ctx)
	if !in.Keep { // first: a call that is cut short may have made it
		err := h.AtEnd(ctx, sdk.Script{Name: "file_set", Text: text("keep_out", "file_set"), Args: []string{"absent", dir, "1"}})
		if err != nil {
			return pathOut{}, err
		}
	}
	_, err := do(ctx, h, sdk.Script{Name: "file_tempdir", Args: []string{dir}})
	return pathOut{Path: dir}, err
}

// tempdir is the temporary directory of a call: a call that is repeated finds
// the one it made (.specs/sidera-durability.md §4.5).
func tempdir(ctx sdk.Ctx) string { return "/tmp/.sr." + ctx.Key() }

type unpackIn struct {
	Src     string   `sidera:"src,project_file" doc:"a .tar (also .gz, .bz2, .xz, .zst) or .zip file of the project"`
	HostSrc sdk.Path `sidera:"host_src" doc:"an archive that is on the host already, such as one file.download brought, instead of src; it is kept"`
	Dest    sdk.Path `sidera:"dest,required" doc:"the directory to unpack it in, made if it is missing"`
	Creates sdk.Path `sidera:"creates,required" doc:"a path the archive brings: once it exists, nothing is done"`
	Strip   int      `sidera:"strip" doc:"leading directories to drop from the names (tar only)"`
}

// formats are the endings of archives, and the tools of the host they need.
var formats = []struct {
	suffix, format string
	tools          []string
}{
	{".tar", "tar", []string{"tar"}}, {".tar.gz", "gz", []string{"tar", "gzip"}}, {".tgz", "gz", []string{"tar", "gzip"}},
	{".tar.bz2", "bz2", []string{"tar", "bzip2"}}, {".tar.xz", "xz", []string{"tar", "xz"}}, {".tar.zst", "zst", []string{"tar", "zstd"}},
	{".zip", "zip", []string{"unzip"}},
}

// fileUnpack plans file.unpack. An archive cannot be compared with a
// directory, so the path creates says whether it was unpacked before: if that
// is there, nothing is done, and if it is not there after unpacking, the call
// fails. An archive of the project is sent to a private directory of the
// host, which is removed also when the call is cancelled; one that is on the
// host is used where it is.
func (e Env) fileUnpack(ctx sdk.Ctx, h sdk.Host, in unpackIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	if err := absolute(in.Dest); err != nil {
		return p, nil, err
	}
	p.Out.Path = string(in.Dest)
	name := in.Src
	switch {
	case (in.Src == "") == (in.HostSrc == ""):
		return p, nil, invalid("src and host_src: give one of them")
	case in.HostSrc != "":
		if err := absolute(in.HostSrc); err != nil {
			return p, nil, err
		}
		name = string(in.HostSrc)
	}
	format, tools := "", []string(nil)
	for _, f := range formats {
		if strings.HasSuffix(name, f.suffix) {
			format, tools = f.format, f.tools
		}
	}
	if format == "" || in.Strip < 0 || format == "zip" && in.Strip > 0 {
		return p, nil, invalid("src %q, strip %d: want a .tar, .tar.gz, .tgz, .tar.bz2, .tar.xz, .tar.zst or .zip file, and strip for tar only", name, in.Strip)
	}
	s, err := look(ctx, h, in.Creates, false)
	if err != nil {
		return p, nil, err
	}
	if p.Changed = s.Type == "absent"; p.Changed {
		p.Diff = fmt.Sprintf("%s: unpack %s\n", in.Dest, name)
	}
	return p, func(*pathOut) (applyErr error) {
		have, err := h.Features(ctx, tools...)
		if err != nil {
			return err
		}
		for _, t := range tools {
			if have[t] == "" {
				return sdk.Errorf("missing_tool", "unpacking %s needs %s, which is not installed", name, t)
			}
		}
		if err := set(ctx, h, "directory", in.Dest, "", "", "1"); err != nil {
			return err
		}
		if in.HostSrc != "" {
			if _, err := do(ctx, h, sdk.Script{Name: "file_unpack", Args: []string{name, string(in.Dest), format, strconv.Itoa(in.Strip), "1"}}); err != nil {
				return err
			}
			return brought(ctx, h, name, in.Creates)
		}
		info, err := os.Stat(e.local(in.Src))
		if err != nil {
			return sdk.Errorf("local_file", "%v", err)
		}
		dir := tempdir(ctx)
		if _, err := do(ctx, h, sdk.Script{Name: "file_tempdir", Args: []string{dir, strconv.FormatInt(info.Size(), 10)}}); err != nil {
			return err
		}
		defer func() {
			cleanup := ctx
			var cancel context.CancelFunc
			cleanup.Context, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := set(cleanup, h, "absent", sdk.Path(dir), "1"); err != nil {
				applyErr = errors.Join(applyErr, err)
			}
		}()
		archive := path.Join(dir, "archive")
		if err := put(ctx, h, e.local(in.Src), archive, attributes{mode: "600"}); err != nil {
			return err
		}
		if _, err := do(ctx, h, sdk.Script{Name: "file_unpack", Args: []string{archive, string(in.Dest), format, strconv.Itoa(in.Strip)}}); err != nil {
			return err
		}
		return brought(ctx, h, in.Src, in.Creates)
	}, nil
}

// brought fails unless the archive name brought the path creates.
func brought(ctx sdk.Ctx, h sdk.Host, name string, creates sdk.Path) error {
	s, err := look(ctx, h, creates, false)
	if err == nil && s.Type == "absent" {
		err = sdk.Errorf("precondition", "%s is unpacked, but it did not bring %s", name, creates)
	}
	return err
}
