package std

import (
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type lineIn struct {
	Path     sdk.Path `sidera:"path,required" doc:"the file"`
	Line     string   `sidera:"line,required" doc:"the line, without its end"`
	State    string   `sidera:"state,enum=present|absent,default=present" doc:"present makes sure the line is there; absent removes it, or the lines that match"`
	Match    string   `sidera:"match" doc:"regular expression (RE2) of the line to replace, the last that matches; with state = \"absent\", of the lines to remove"`
	After    string   `sidera:"after" doc:"regular expression: a new line goes after the last line that matches (default: at the end)"`
	Before   string   `sidera:"before" doc:"regular expression: a new line goes before the first line that matches (default: at the end)"`
	Create   bool     `sidera:"create" doc:"make the file if there is none"`
	Mode     string   `sidera:"mode" doc:"octal"`
	Owner    string   `sidera:"owner" doc:"its owner, by name or number"`
	Group    string   `sidera:"group" doc:"its group, by name or number"`
	Validate []string `sidera:"validate" doc:"a program and its arguments, one of which contains {}, the path of the new file: unless it succeeds, the old file stays"`
}

type blockIn struct {
	Path     sdk.Path `sidera:"path,required" doc:"the file"`
	Block    string   `sidera:"block" doc:"the text between the markers; none removes the block"`
	Marker   string   `sidera:"marker,default=# {mark} managed by sidera" doc:"the lines around the block; {mark} becomes BEGIN and END"`
	After    string   `sidera:"after" doc:"regular expression: a new block goes after the last line that matches (default: at the end)"`
	Before   string   `sidera:"before" doc:"regular expression: a new block goes before the first line that matches (default: at the end)"`
	Create   bool     `sidera:"create" doc:"make the file if there is none"`
	Mode     string   `sidera:"mode" doc:"octal"`
	Owner    string   `sidera:"owner" doc:"its owner, by name or number"`
	Group    string   `sidera:"group" doc:"its group, by name or number"`
	Validate []string `sidera:"validate" doc:"a program and its arguments, one of which contains {}, the path of the new file: unless it succeeds, the old file stays"`
}

type replaceIn struct {
	Path     sdk.Path `sidera:"path,required" doc:"the file"`
	Regex    string   `sidera:"regex,required" doc:"regular expression (RE2); ^ and $ match at every line"`
	Repl     string   `sidera:"repl" doc:"the replacement; $1 or ${name} is a group, $$ a dollar sign"`
	Validate []string `sidera:"validate" doc:"a program and its arguments, one of which contains {}, the path of the new file: unless it succeeds, the old file stays"`
}

// editOps are the operations that change a part of a text file. Each gives
// edit a function from the old text to the new one, which must leave its own
// result as it is, so that a second run changes nothing.
func editOps() []sdk.Operation {
	return []sdk.Operation{
		planned("line", doc("file.line"), func(ctx sdk.Ctx, h sdk.Host, in lineIn) (sdk.Plan[fileOut], func(*fileOut) error, error) {
			none := in.Create || in.State == "absent" // nothing to remove from no file
			return edit(ctx, h, in.Path, none, in.Mode, in.Owner, in.Group, in.Validate, func(s string) (string, error) { return editLine(s, in) })
		}),
		planned("block", doc("file.block"), func(ctx sdk.Ctx, h sdk.Host, in blockIn) (sdk.Plan[fileOut], func(*fileOut) error, error) {
			return edit(ctx, h, in.Path, in.Create, in.Mode, in.Owner, in.Group, in.Validate, func(s string) (string, error) { return editBlock(s, in) })
		}),
		planned("replace", doc("file.replace"), func(ctx sdk.Ctx, h sdk.Host, in replaceIn) (sdk.Plan[fileOut], func(*fileOut) error, error) {
			return edit(ctx, h, in.Path, false, "", "", "", in.Validate, func(s string) (string, error) { return editReplace(s, in) })
		}),
	}
}

// edit reads a file, changes its text here and writes it back, unless someone
// changed it in the meantime. With none, f may also get the empty text of a file
// that is not there.
func edit(ctx sdk.Ctx, h sdk.Host, path sdk.Path, none bool, mode, owner, group string, validate []string, f func(string) (string, error)) (p sdk.Plan[fileOut], _ func(*fileOut) error, err error) {
	a, err := attrsOf(mode, owner, group)
	if err != nil {
		return p, nil, err
	}
	s, err := look(ctx, h, path, false)
	if err == nil {
		err = s.regular(path)
	}
	if err != nil {
		return p, nil, err
	}
	if s.Type == "absent" && !none {
		return p, nil, sdk.Errorf("precondition", "%s does not exist", path)
	}
	old, err := content(ctx, h, path, s)
	if err != nil {
		return p, nil, err
	}
	if s.Type == "file" {
		s.Sum = checksum(old) // of what is edited, not of what may be there by now
	}
	text, err := f(string(old))
	if err != nil {
		return p, nil, err
	}
	if s.Type == "absent" && text == "" {
		p.Out = fileOut{Path: string(path)} // nothing to remove from nothing
		return p, nil, nil
	}
	return write(ctx, h, path, s, old, []byte(text), a, "", false, validate)
}

// unix does an edit on lines that end with LF. In a text whose lines all end with
// CR LF, f does not see the CR, and the result has it at the end of every line. A
// text that mixes both stays as it is, as nobody can say what a new line should
// get.
func unix(s string, f func(s string, crlf bool) (string, error)) (string, error) {
	n := strings.Count(s, "\r\n")
	if n == 0 || n != strings.Count(s, "\n") {
		return f(s, false)
	}
	out, err := f(strings.ReplaceAll(s, "\r\n", "\n"), true)
	return strings.ReplaceAll(out, "\n", "\r\n"), err
}

// pattern compiles a regular expression of a course.
func pattern(name, s string) (*regexp.Regexp, error) {
	if s == "" {
		return nil, nil
	}
	re, err := regexp.Compile("(?m)" + s)
	if err != nil {
		return nil, invalid("%s: %v", name, err)
	}
	return re, nil
}

// split gives the lines of a text without their ends, and join puts them
// back with one at the end of the last.
func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// join is the reverse of split: the lines, each with its newline.
func join(ls []string) string {
	if len(ls) == 0 {
		return ""
	}
	return strings.Join(ls, "\n") + "\n"
}

// place is the index where new lines go: after the last line that matches
// after, before the first one that matches before, or at the end. The first,
// since what is asked to stand before something, such as the Match blocks of
// sshd_config, has to stand before all of it.
func place(ls []string, after, before string) (int, error) {
	if after != "" && before != "" {
		return 0, invalid("after and before: give one of them")
	}
	re, err := pattern("before", before)
	if err != nil {
		return 0, err
	}
	if re != nil {
		if i := slices.IndexFunc(ls, re.MatchString); i >= 0 {
			return i, nil
		}
		return len(ls), nil
	}
	if re, err = pattern("after", after); err != nil || re == nil {
		return len(ls), err
	}
	for i, l := range slices.Backward(ls) {
		if re.MatchString(l) {
			return i + 1, nil
		}
	}
	return len(ls), nil
}

// editLine makes sure that the text s has the line, or that it does not. With
// match, the last line that matches is replaced; without a match, or without
// match, the line goes to the place that after or before names, unless it is there
// already. With state absent, every line that is equal or matches is removed.
func editLine(s string, in lineIn) (string, error) {
	if strings.Contains(in.Line, "\n") {
		return "", invalid("line: it has more than one line; use file.block")
	}
	return unix(s, func(s string, crlf bool) (string, error) {
		if crlf {
			in.Line = strings.TrimSuffix(in.Line, "\r")
		}
		return editLines(s, in)
	})
}

// editLines is editLine for a text whose lines end with LF.
func editLines(s string, in lineIn) (string, error) {
	re, err := pattern("match", in.Match)
	if err != nil {
		return "", err
	}
	ls := split(s)
	if in.State == "absent" {
		kept := slices.DeleteFunc(slices.Clone(ls), func(l string) bool { return l == in.Line || re != nil && re.MatchString(l) })
		if len(kept) == len(ls) {
			return s, nil
		}
		return join(kept), nil
	}
	if re != nil {
		for i, l := range slices.Backward(ls) {
			if re.MatchString(l) {
				if l == in.Line {
					return s, nil
				}
				ls[i] = in.Line
				return join(ls), nil
			}
		}
	}
	if slices.Contains(ls, in.Line) {
		return s, nil
	}
	i, err := place(ls, in.After, in.Before)
	if err != nil {
		return "", err
	}
	return join(slices.Insert(ls, i, in.Line)), nil
}

// editBlock makes sure that the text s has the block between its two markers,
// or neither the block nor the markers if the block is empty. A block that is
// there is replaced where it is; a new one goes to the place that after
// or before names. It refuses with only one marker, or with the two in the wrong
// order, as what lies between them cannot be known, and with a block that is there
// twice, as nobody can say which one counts.
func editBlock(s string, in blockIn) (string, error) {
	if strings.Count(in.Marker, "{mark}") != 1 || strings.Contains(in.Marker, "\n") {
		return "", invalid("marker: want one line with {mark} in it")
	}
	return unix(s, func(s string, crlf bool) (string, error) {
		if crlf {
			in.Block = strings.ReplaceAll(in.Block, "\r\n", "\n")
		}
		return editBlockLines(s, in)
	})
}

// editBlockLines is editBlock for a text whose lines end with LF.
func editBlockLines(s string, in blockIn) (string, error) {
	begin, end := strings.Replace(in.Marker, "{mark}", "BEGIN", 1), strings.Replace(in.Marker, "{mark}", "END", 1)
	var block []string
	if in.Block != "" {
		body := split(in.Block)
		if slices.Contains(body, begin) || slices.Contains(body, end) {
			return "", invalid("block: it has the marker in it")
		}
		block = slices.Concat([]string{begin}, body, []string{end})
	}
	ls := split(s)
	from, to := slices.Index(ls, begin), slices.Index(ls, end)
	again := func(i int, marker string) bool { return i >= 0 && slices.Contains(ls[i+1:], marker) }
	switch {
	case from < 0 && to < 0:
		if block == nil {
			return s, nil
		}
		i, err := place(ls, in.After, in.Before)
		if err != nil {
			return "", err
		}
		return join(slices.Insert(ls, i, block...)), nil
	case from < 0 || to < from:
		return "", sdk.Errorf("precondition", "the markers of the block are damaged: put them right by hand")
	case again(from, begin) || again(to, end):
		return "", sdk.Errorf("precondition", "a marker of the block is there more than once: remove what is too much by hand")
	case slices.Equal(ls[from:to+1], block):
		return s, nil
	}
	return join(slices.Replace(ls, from, to+1, block...)), nil
}

// editReplace replaces all that the expression matches in s. It tries the
// expression on the result too, and refuses one that would change it again,
// since then no run would ever find the file as it should be.
func editReplace(s string, in replaceIn) (string, error) {
	re, err := pattern("regex", in.Regex)
	if err != nil {
		return "", err
	}
	if re == nil {
		return "", invalid("regex: no expression")
	}
	return unix(s, func(s string, crlf bool) (string, error) {
		repl := in.Repl
		if crlf {
			repl = strings.ReplaceAll(repl, "\r\n", "\n")
		}
		out := re.ReplaceAllString(s, repl)
		if again := re.ReplaceAllString(out, repl); again != out {
			return "", invalid("regex %q matches its own replacement: every run would change the file again", in.Regex)
		}
		return out, nil
	})
}
