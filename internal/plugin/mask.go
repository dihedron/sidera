package plugin

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/dihedron/sidera/internal/redact"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// shownHeaders are the headers, and the metadata of gRPC, whose values say
// something to a person and are never secrets. Of every other one the events have
// the name only: a list of those to hide would miss the next one.
var shownHeaders = map[string]bool{
	"accept": true, "content-type": true, "content-length": true, "location": true, "retry-after": true, "etag": true, "date": true,
	"x-request-id": true, "x-openstack-request-id": true, "x-compute-request-id": true,
	"openstack-api-version": true, "x-openstack-nova-api-version": true, "api-version": true,
}

// sensitiveNames are parts of the names of fields and parameters whose values are
// secrets, besides those that the redactor knows.
var sensitiveNames = []string{"private", "signature", "credential", "passwd", "passphrase", "apikey"}

// sensitiveWords are whole names of the same kind, too short to look for inside
// others. Stores of files sign addresses with them, and such an address is as good
// as a password for some minutes: sig is Azure's, and jwt is GitHub's.
var sensitiveWords = map[string]bool{"sig": true, "jwt": true, "hmac": true}

// queried is an address with parameters, inside a text.
var queried = regexp.MustCompile(`https?://[^\s"'<>?]+\?[^\s"'<>]+`)

// mask takes the secrets out of a request, by the names of what holds them and
// by the values that the run knows.
type mask struct {
	red   *redact.Redactor
	names map[string]bool // more names that the plugin gave, as plain makes them
}

func newMask(red *redact.Redactor, names []string) *mask {
	if red == nil {
		red = redact.New()
	}
	m := &mask{red: red, names: map[string]bool{}}
	for _, n := range names {
		m.names[snake(n)] = true
	}
	return m
}

// snake is a name in lower case with underscores: adminPass, Admin-Pass and
// admin_pass are one name.
func snake(name string) string {
	var b strings.Builder
	lower := false // the letter before was one
	for _, r := range name {
		switch {
		case r == '-' || r == '.' || r == ' ':
			r = '_'
		case unicode.IsUpper(r) && lower:
			b.WriteByte('_')
		}
		lower = unicode.IsLower(r) || unicode.IsDigit(r)
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// secret says whether the value under a name is one.
func (m *mask) secret(name string) bool {
	name = snake(name)
	if m.names[name] || sensitiveWords[name] || m.red.Sensitive(name) {
		return true
	}
	for _, part := range sensitiveNames {
		if strings.Contains(name, part) {
			return true
		}
	}
	return false
}

// headers are pairs of a name and a value.
func (m *mask) headers(list []*pluginv1.Header) []any {
	out := []any{}
	for _, h := range list {
		name, value := h.GetName(), redact.Mask
		if low := strings.ToLower(name); shownHeaders[low] && !m.names[snake(name)] {
			if value = m.red.String(h.GetValue()); low == "location" {
				value = m.address(h.GetValue())
			}
		}
		out = append(out, []any{name, value})
	}
	return out
}

// address is a URL without its user and password, its fragment and the values of
// parameters that are secrets.
func (m *mask) address(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return "(not a URL)" // and nothing says what is in it
	}
	u.User, u.Fragment, u.RawFragment = nil, "", ""
	if path := m.red.String(u.Path); path != u.Path {
		u.Path, u.RawPath = path, ""
	}
	u.RawQuery = m.form(u.RawQuery)
	return m.red.String(u.String())
}

// text is a text without its secrets, also those in the addresses that it names, as
// the error of a request does.
func (m *mask) text(s string) string {
	return m.red.String(queried.ReplaceAllStringFunc(s, m.address))
}

// form masks the values of a query or of a form, and keeps their order. The mask
// is written as it is, so that a person knows it.
func (m *mask) form(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		k, v, has := strings.Cut(part, "=")
		name, err := url.QueryUnescape(k)
		value, verr := url.QueryUnescape(v)
		if err != nil || verr != nil {
			parts[i] = redact.Mask
			continue
		}
		if clean := m.red.String(name); clean != name {
			k = clean
		}
		if has {
			if m.secret(name) {
				v = redact.Mask
			} else if clean := m.red.String(value); clean != value {
				v = strings.ReplaceAll(url.QueryEscape(clean), url.QueryEscape(redact.Mask), redact.Mask)
			}
			k += "=" + v
		}
		parts[i] = k
	}
	return strings.Join(parts, "&")
}

// body is what the events say of a body: its type, its size and, if it is JSON or
// a form that came whole, its text without the secrets.
func (m *mask) body(b *pluginv1.Body) map[string]any {
	if b == nil {
		return nil
	}
	out := map[string]any{"content_type": m.red.String(b.GetContentType()), "size": b.GetSize()}
	if int64(len(b.GetContent())) != b.GetSize() || b.GetSize() == 0 {
		return out
	}
	kind, _, _ := mime.ParseMediaType(b.GetContentType())
	switch {
	case kind == "application/x-www-form-urlencoded":
		out["text"] = m.form(string(b.GetContent()))
	case kind == "" || strings.HasSuffix(kind, "json"):
		if text, ok := m.json(b.GetContent()); ok {
			out["text"] = text
		}
	}
	return out
}

// bodies are those of the messages of a stream.
func (m *mask) bodies(list []*pluginv1.Body) []any {
	out := []any{}
	for _, b := range list {
		out = append(out, m.body(b))
	}
	return out
}

// json masks a document, and keeps the order of its fields. It works on the
// values and not on the text, where a secret with a quote or a line break looks
// different. false if it is not JSON.
func (m *mask) json(raw []byte) (string, bool) {
	if !json.Valid(raw) { // which also bounds how deep it goes
		return "", false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var b bytes.Buffer
	if err := m.value(d, &b); err != nil {
		return "", false
	}
	return b.String(), true
}

// value copies the next value of d.
func (m *mask) value(d *json.Decoder, b *bytes.Buffer) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	open, nested := t.(json.Delim)
	if !nested {
		if s, ok := t.(string); ok {
			t = m.text(s)
		}
		return write(b, t)
	}
	b.WriteRune(rune(open))
	for first := true; d.More(); first = false {
		if !first {
			b.WriteString(", ")
		}
		if open == '{' {
			k, err := d.Token()
			if err != nil {
				return err
			}
			name, _ := k.(string)
			if err := write(b, m.red.String(name)); err != nil {
				return err
			}
			b.WriteString(": ")
			if m.secret(name) {
				var hidden json.RawMessage
				if err := d.Decode(&hidden); err != nil {
					return err
				}
				if string(hidden) == "null" {
					b.WriteString("null")
				} else {
					b.WriteString(`"` + redact.Mask + `"`)
				}
				continue
			}
		}
		if err := m.value(d, b); err != nil {
			return err
		}
	}
	end, err := d.Token()
	if err != nil {
		return err
	}
	b.WriteRune(rune(end.(json.Delim))) //nolint:forcetypeassert // More said so
	return nil
}

// write writes a value that is not nested, with < and > as they are.
func write(b *bytes.Buffer, v any) error {
	e := json.NewEncoder(b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return err
	}
	b.Truncate(b.Len() - 1) // the line break of Encode
	return nil
}
