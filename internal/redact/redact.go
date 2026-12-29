// Package redact masks secrets before any output leaves the engine (spec §4
// and §11): the values of resolved secrets, wherever they appear in text, and
// whole values whose name looks sensitive (passwords, tokens, keys). Every
// sink (events, logs, diffs, captured streams, run records) writes through it.
package redact

import (
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
)

// Mask replaces a secret.
const Mask = "***"

// MinLen is the shortest value masked in free text: shorter values would
// mask ordinary words. Field still masks a short value under a sensitive name.
const MinLen = 4

// TokenPrefix begins every token of the API of "sidera serve". What follows is
// tokenLen-len(TokenPrefix) characters of base32. A text of that form is masked
// without being registered, as the engine cannot know those tokens.
const (
	TokenPrefix = "sidera_"
	tokenLen    = len(TokenPrefix) + 52
)

// token is how many bytes at the start of s have the form of a token: tokenLen
// for a whole one.
func token(s string) int {
	n := 0
	for n < min(len(s), tokenLen) {
		c := s[n]
		if n < len(TokenPrefix) && c != TokenPrefix[n] || n >= len(TokenPrefix) && (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			break
		}
		n++
	}
	return n
}

// DefaultPatterns are the name patterns of sensitive values (case-insensitive
// globs, matched with path.Match).
var DefaultPatterns = []string{"*password*", "*token*", "*secret*", "*_key"}

// Redactor holds the secrets to mask. It is safe for concurrent use; values
// added while a Writer is open are masked in what that writer has not yet
// written.
type Redactor struct {
	mu       sync.RWMutex
	values   []string // longest first, so a secret containing another is masked whole
	patterns []string
}

// New returns a redactor that treats names matching patterns as sensitive;
// with no patterns, DefaultPatterns.
func New(patterns ...string) *Redactor {
	if len(patterns) == 0 {
		patterns = DefaultPatterns
	}
	r := &Redactor{}
	for _, p := range patterns {
		r.patterns = append(r.patterns, strings.ToLower(p))
	}
	return r
}

// Add registers a secret value; values shorter than MinLen are ignored.
func (r *Redactor) Add(value string) {
	if len(value) < MinLen {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Contains(r.values, value) {
		return
	}
	next := make([]string, len(r.values)+1)
	copy(next, r.values)
	next[len(r.values)] = value
	slices.SortStableFunc(next, func(a, b string) int { return len(b) - len(a) })
	r.values = next
}

// Len is the number of values registered.
func (r *Redactor) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.values)
}

// Sensitive says whether a value named name is masked whole.
func (r *Redactor) Sensitive(name string) bool {
	name = strings.ToLower(name)
	for _, p := range r.patterns {
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}

// Field masks value whole when name is sensitive, and its registered secrets
// otherwise.
func (r *Redactor) Field(name, value string) string {
	if r.Sensitive(name) {
		return Mask
	}
	return r.String(value)
}

// String masks every registered secret and every token in s.
func (r *Redactor) String(s string) string {
	values := r.snapshot()
	if len(values) == 0 && !strings.Contains(s, TokenPrefix) {
		return s
	}
	var b strings.Builder
	scan(&b, s, values, true)
	return b.String()
}

// snapshot gives the secrets known now. Add never changes a slice that was
// given out, so it can be read without the lock.
func (r *Redactor) snapshot() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.values
}

// scan writes s to b with the secrets and the tokens masked, leftmost and longest first. When
// final is false it stops at the first position where a longer input could
// still complete a secret, and returns how much of s it consumed (all of it
// when final is true).
func scan(b *strings.Builder, s string, values []string, final bool) int {
	maxLen := tokenLen
	if len(values) > 0 {
		maxLen = max(maxLen, len(values[0]))
	}
	i := 0
	for i < len(s) {
		rest := s[i:]
		if !final && len(rest) < maxLen && couldGrow(rest, values) {
			return i
		}
		matched := 0
		for _, v := range values {
			if strings.HasPrefix(rest, v) {
				matched = len(v)
				break
			}
		}
		if token(rest) == tokenLen {
			matched = max(matched, tokenLen)
		}
		if matched > 0 {
			b.WriteString(Mask)
			i += matched
		} else {
			b.WriteByte(s[i])
			i++
		}
	}
	return i
}

// couldGrow says whether rest is a proper prefix of a secret or a token longer
// than it.
func couldGrow(rest string, values []string) bool {
	if len(rest) < tokenLen && token(rest) == len(rest) {
		return true
	}
	for _, v := range values {
		if len(v) > len(rest) && strings.HasPrefix(v, rest) {
			return true
		}
	}
	return false
}

// ErrClosed is returned by a write to a closed Writer.
var ErrClosed = errors.New("redact: write to a closed writer")

// Writer returns a writer that masks secrets in a stream before passing it
// to w, holding back only the bytes that could still be the start of a
// secret. Close flushes them; it does not close w.
func (r *Redactor) Writer(w io.Writer) io.WriteCloser {
	return &writer{r: r, w: w}
}

type writer struct {
	r      *Redactor
	w      io.Writer
	held   string
	closed bool
}

// Write masks the secrets in p and passes it on. A secret may be split
// between two calls, so the end of p that could be the start of one is held
// back until the next call or Close.
func (x *writer) Write(p []byte) (int, error) {
	if x.closed {
		return 0, ErrClosed
	}
	if err := x.emit(x.held+string(p), false); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close writes what was held back. It does not close the writer below.
func (x *writer) Close() error {
	if x.closed {
		return nil
	}
	x.closed = true
	return x.emit(x.held, true)
}

// emit masks s and writes it, but for the end that may be the start of a
// secret, which it keeps in held. With final, nothing is kept.
func (x *writer) emit(s string, final bool) error {
	values := x.r.snapshot()
	var b strings.Builder
	n := scan(&b, s, values, final)
	x.held = s[n:]
	if b.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(x.w, b.String())
	return err
}
