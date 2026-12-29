package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/dihedron/sidera/internal/serve/store"
)

// id is the number in the path. One that is no number names nothing.
func id(r *http.Request) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, store.ErrNotFound
	}
	return n, nil
}

// query reads what follows the path. A name that is not in names is an error:
// a filter with a typing error would give everything.
func query(r *http.Request, names ...string) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, bad("invalid_query", "The query cannot be read.")
	}
	for name, values := range q {
		if !slices.Contains(names, name) || len(values) != 1 {
			return nil, bad("invalid_query", "The query has %q: want each of %q at most once.", name, names)
		}
	}
	return q, nil
}

// natural is a number of a query, from 0 to most, or def if it is not there.
func natural(q url.Values, name string, def, most int64) (int64, error) {
	if !q.Has(name) {
		return def, nil
	}
	n, err := strconv.ParseInt(q.Get(name), 10, 64)
	if err != nil || n < 0 || n > most {
		return 0, bad("invalid_query", "%s: want a number from 0 to %d.", name, most)
	}
	return n, nil
}

// limit is how many things of a list are wanted.
func limit(q url.Values) (int, error) {
	n, err := natural(q, "limit", 50, 200)
	if err == nil && n == 0 {
		err = bad("invalid_query", "limit: want a number from 1 to 200.")
	}
	return int(n), err
}

// read reads the body of a request, strictly, and returns it as it came. With
// optional, there may be none.
func read(r *http.Request, into any, optional bool) ([]byte, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, err
		}
		return nil, bad("invalid_body", "The body cannot be read.")
	}
	if len(b) == 0 && optional {
		return b, nil
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return nil, &refusal{http.StatusUnsupportedMediaType, "not_json", "Send the body as JSON, with Content-Type: application/json."}
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return nil, bad("invalid_body", "The body: %v.", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, bad("invalid_body", "The body: something follows the JSON object.")
	}
	return b, nil
}

// texts are the values of parameters as the command line takes them: a string
// as it is, and everything else as JSON.
func texts(params map[string]json.RawMessage) (map[string]string, error) {
	out := map[string]string{}
	for name, raw := range params {
		switch raw[0] {
		case '"':
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return nil, bad("invalid_body", "The parameter %q: %v.", name, err)
			}
			out[name] = text
		case 'n':
			return nil, bad("invalid_body", "The parameter %q is null: leave it out to have its default.", name)
		default:
			out[name] = string(raw)
		}
	}
	return out, nil
}

// once takes the key of a request that may be repeated, if it has one, with
// the hash of what is asked: the path and the body.
func once(r *http.Request, body []byte, a *store.Asking) error {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) == 0 {
		return nil
	}
	if key := keys[0]; len(keys) > 1 || key == "" || len(key) > 200 || slices.ContainsFunc([]byte(key), func(c byte) bool { return c < ' ' || c > '~' }) {
		return bad("invalid_key", "Idempotency-Key: want one, of 1 to 200 printable ASCII characters.")
	}
	sum := sha256.Sum256(append([]byte(r.URL.Path+"\x00"), body...))
	a.Key, a.Hash = keys[0], sum[:]
	return nil
}
