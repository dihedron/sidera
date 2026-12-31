package web

import (
	"regexp"
	"strings"
)

// piece is a part of a script in one colour. Class is a class of the
// stylesheet; "" for none.
type piece struct{ Class, Text string }

var (
	otherShebang = regexp.MustCompile(`^#![^\n]*`)
	aShell       = regexp.MustCompile(`\b(ba|da|a|k|z)?sh\b`)
	assignment   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)
	variable     = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*|[0-9@*#?$!-])`)
	hereMark     = regexp.MustCompile(`^<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z0-9_]+))`)
	keywords     = map[string]bool{
		"if": true, "then": true, "else": true, "elif": true, "fi": true, "for": true, "while": true, "until": true, "do": true, "done": true,
		"case": true, "esac": true, "in": true, "{": true, "}": true, "!": true, "[[": true, "function": true,
	}
)

// here is a here-document whose text begins on the next line.
type here struct {
	end  string
	tabs bool // before the end are allowed
}

// shell cuts a script of a shell into pieces, so that a page can colour them.
// Their texts are the script, whatever it is: the colours may be wrong where a
// script is unusual or no script at all, never the text. It goes through the
// script once. One that names another interpreter stays in one piece.
func shell(text string) (list []piece) {
	start := 0 // of the last piece
	add := func(class string, from, to int) {
		if last := len(list) - 1; last >= 0 && list[last].Class == class {
			list[last].Text = text[start:to]
			return
		}
		start = from
		list = append(list, piece{class, text[from:to]})
	}
	if first := otherShebang.FindString(text); first != "" && !aShell.MatchString(first) {
		add("", 0, len(text))
		return list
	}
	var (
		open     []byte // what is not closed yet: ", ( and ` as they are, and s for $(
		pending  []here
		command  = true  // a command may come next
		pattern  = false // a pattern of case comes next
		choosing = false // between case and its in
		value    = false // the value of an assignment: a command may come after it
	)
	within := func(c byte) bool { return len(open) > 0 && open[len(open)-1] == c }
	for i := 0; i < len(text); {
		rest, class := text[i:], ""
		if within('"') {
			class = "tok-string"
		}
		n := 1 // the length of the next piece
		switch c := text[i]; {
		case c == '\\':
			n = min(2, len(rest))
			command = command && strings.HasPrefix(rest, "\\\n")
		case strings.HasPrefix(rest, "$(("): // arithmetic: no commands
			n, class, command, value = 3, "tok-variable", false, false
			open = append(open, 's', '(')
		case strings.HasPrefix(rest, "$("):
			value = false
			n, class, command = 2, "tok-variable", true
			open = append(open, 's')
		case strings.HasPrefix(rest, "${"):
			n, class, command = braces(rest), "tok-variable", false
		case c == '$' && variable.MatchString(rest):
			n, class, command = len(variable.FindString(rest)), "tok-variable", false
		case c == '`':
			class, command = "tok-variable", true
			if within('`') {
				open, command = open[:len(open)-1], false
			} else {
				open = append(open, c)
			}
		case c == '"':
			class, command = "tok-string", false
			if within(c) {
				open = open[:len(open)-1]
			} else {
				open = append(open, c)
			}
		case within('"'):
			n = until(rest, "\\$`\"")
		case c == '\'':
			class, command = "tok-string", false
			if end := strings.IndexByte(rest[1:], '\''); end >= 0 {
				n = end + 2
			} else {
				n = len(rest)
			}
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", text[i-1]) >= 0):
			n, class = until(rest, "\n"), "tok-comment"
		case c == '\n':
			command, value = !pattern, false
			if len(pending) > 0 {
				add("", i, i+1)
				i++
				n, class = heres(text[i:], pending), "tok-string"
				pending = nil
			}
		case hereMark.MatchString(rest) && !strings.HasPrefix(rest, "<<<"):
			m := hereMark.FindStringSubmatch(rest)
			n, command = len(m[0]), false
			pending = append(pending, here{m[2] + m[3] + m[4], m[1] != ""})
		case c == '(':
			command = true
			open = append(open, c)
		case c == ')':
			switch {
			case pattern && !within('('):
				pattern, command = false, true
			case within('s'):
				class, command = "tok-variable", false
				open = open[:len(open)-1]
			case within('('):
				open = open[:len(open)-1]
			default: // of a function or a pattern
				command = true
			}
		case strings.HasPrefix(rest, ";;"):
			n, pattern, command = 2, true, false
		case c == '&' && i > 0 && (text[i-1] == '>' || text[i-1] == '<'): // as in 2>&1
			command = false
		case strings.IndexByte(";|&", c) >= 0:
			command, value = !pattern, false
		case strings.IndexByte(" \t\r<>=", c) >= 0:
			command, value = command || value, false
		default:
			n = until(rest, " \t\r\n;|&()<>'\"`$\\")
			word := rest[:n]
			switch set := assignment.FindString(word); {
			case pattern:
				if word == "esac" {
					class, pattern = "tok-keyword", false
				}
			case word == "in" && !command:
				if choosing || forIn(list) {
					class = "tok-keyword"
				}
				pattern, choosing = pattern || choosing, false
			case command && keywords[word]:
				class = "tok-keyword"
				command = word != "for" && word != "case" && word != "function" && word != "[["
				choosing = choosing || word == "case"
			case command && set != "":
				n, class, value = len(set), "tok-variable", true
			case command && !value:
				class, command = "tok-command", false
			}
		}
		if n > 0 {
			add(class, i, i+n)
		}
		i += n
	}
	return list
}

// forIn says whether the last pieces are "for NAME ".
func forIn(list []piece) bool {
	last := len(list) - 1
	return last >= 1 && list[last-1].Text == "for" && len(strings.Fields(list[last].Text)) == 1
}

// until is the number of bytes before the first of stop, and at least one.
func until(text, stop string) int {
	if n := strings.IndexAny(text[1:], stop); n >= 0 {
		return n + 1
	}
	return len(text)
}

// braces is the length of the ${...} at the start of the text.
func braces(text string) int {
	depth := 0
	for i := range len(text) {
		switch text[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i + 1
			}
		case '\n':
			return i
		}
	}
	return len(text)
}

// heres is the length of the here-documents at the start of the text, with the
// lines that end them.
func heres(text string, list []here) (n int) {
	for line := range strings.Lines(text) {
		n += len(line)
		line = strings.TrimSuffix(line, "\n")
		if list[0].tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == list[0].end {
			if list = list[1:]; len(list) == 0 {
				break
			}
		}
	}
	return n
}
