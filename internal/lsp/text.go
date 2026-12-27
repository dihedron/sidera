package lsp

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dihedron/sidera/internal/lang"
)

// normal ends the lines of a text with a line feed only. The protocol counts a
// carriage return as a line end too, alone or before a line feed.
func normal(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// units is the length of a text in UTF-16 units, which the protocol counts in.
func units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// lines are those of a text, to turn the places of one side into the other's.
type lines []string

// split makes the lines of a text.
func split(text string) lines { return strings.Split(text, "\n") }

// at is line n, from 1, or "" beyond the end.
func (l lines) at(n int) string {
	if n < 1 || n > len(l) {
		return ""
	}
	return l[n-1]
}

// position turns a line and a column in characters, from 1, into a position of
// the protocol. A column beyond the end of the line is its end.
func (l lines) position(line, col int) position {
	s, n := l.at(line), 0
	for ; col > 1 && s != ""; col-- {
		r, size := utf8.DecodeRuneInString(s)
		n += utf16.RuneLen(r)
		s = s[size:]
	}
	return position{Line: max(line-1, 0), Character: n}
}

// span is that of some characters of a line, from 1; the end is not included.
func (l lines) span(line, from, to int) span {
	return span{Start: l.position(line, from), End: l.position(line, to)}
}

// place turns a position of the protocol into a line and a column. One in the
// middle of a character is before it.
func (l lines) place(p position) (line, col int) {
	n := 0
	col = 1
	for _, r := range l.at(p.Line + 1) {
		if n += utf16.RuneLen(r); n > p.Character {
			break
		}
		col++
	}
	return p.Line + 1, col
}

// word is the span of the name that begins at a place, or of one character.
func (l lines) word(line, col int) span {
	s := l.at(line)
	rest := s[lang.Offset(s, 1, col):]
	n := len([]rune(name.FindString(rest)))
	return l.span(line, col, col+max(n, 1))
}

var (
	name = regexp.MustCompile(`^[\pL_][\pL\pN_]*`)
	// drive is the beginning of a path of Windows in an address: /c:/
	drive = regexp.MustCompile(`^/[A-Za-z]:/`)
)

// fileOf is the path that a file: address names, or "" for any other one, such
// as that of a text not saved yet.
func fileOf(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" && u.Host != "localhost" || !strings.HasPrefix(u.Path, "/") {
		return ""
	}
	p := u.Path
	if drive.MatchString(p) {
		p = p[1:]
	}
	return filepath.Clean(filepath.FromSlash(p))
}

// uriOf is the address of a file.
func uriOf(file string) string {
	p := filepath.ToSlash(file)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
