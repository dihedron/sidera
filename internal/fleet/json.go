package fleet

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/internal/secret"
)

// document is a fleet as data (.specs/sidera-library.md §4): what host() and
// group() take, by the same names.
type document struct {
	Groups []struct {
		Name string         `json:"name"`
		Vars map[string]any `json:"vars"`
		reach
	} `json:"groups"`
	Hosts []struct {
		Name    string         `json:"name"`
		Address string         `json:"address"`
		Port    int            `json:"port"`
		User    string         `json:"user"`
		Become  string         `json:"become"`
		Groups  []string       `json:"groups"`
		Vars    map[string]any `json:"vars"`
		HostKey string         `json:"host_key"`
		reach
	} `json:"hosts"`
}

type reach struct {
	Jump           string `json:"jump"`
	Password       string `json:"password"`
	BecomePassword string `json:"become_password"`
	SSHKey         string `json:"ssh_key"`
}

// secretKey is the only key of an object that stands for a secret among the
// variables: {"$secret": "vault:kv/db#password"}.
const secretKey = "$secret"

// number keeps the integers of variables integers, as Starlark has both.
var number = json.UnmarshalFromFunc(func(d *jsontext.Decoder, v *any) error {
	if d.PeekKind() != '0' {
		return errors.ErrUnsupported // the usual way
	}
	raw, err := d.ReadValue()
	if err != nil {
		return err
	}
	if strings.ContainsAny(string(raw), ".eE") {
		*v, err = strconv.ParseFloat(string(raw), 64)
	} else {
		*v, err = strconv.ParseInt(string(raw), 10, 64)
	}
	return err
})

// AddJSON adds the groups and hosts of a fleet written as JSON. An unknown
// or repeated name is an error, and nothing in it is evaluated.
func (b *Builder) AddJSON(raw []byte) error {
	var doc document
	if err := json.Unmarshal(raw, &doc, json.RejectUnknownMembers(true), json.WithUnmarshalers(number)); err != nil {
		return err
	}
	for _, g := range doc.Groups {
		a, err := g.access()
		if err == nil {
			err = secrets(g.Vars)
		}
		if err != nil {
			return fmt.Errorf("group %s: %w", g.Name, err)
		}
		if err := b.AddGroup(g.Name, g.Vars, a); err != nil {
			return err
		}
	}
	for _, h := range doc.Hosts {
		s := Spec{Name: h.Name, Address: h.Address, Port: h.Port, User: h.User, Become: h.Become, Groups: h.Groups, Vars: h.Vars}
		var err error
		if s.Access, err = h.access(); err == nil {
			err = secrets(h.Vars)
		}
		if err == nil && h.HostKey != "" {
			s.HostKeys, err = ParseHostKeys(h.HostKey)
		}
		if err != nil {
			return fmt.Errorf("host %s: %w", h.Name, err)
		}
		if err := b.AddHost(s); err != nil {
			return err
		}
	}
	return nil
}

// access reads the way into a host. A password or a key must be a
// reference to a secret: one written in the file is refused, and the error
// does not repeat it.
func (r reach) access() (Access, error) {
	a := Access{Jump: r.Jump}
	for _, f := range []struct {
		name, text string
		to         *secret.Ref
	}{{"password", r.Password, &a.Password}, {"become_password", r.BecomePassword, &a.BecomePassword}, {"ssh_key", r.SSHKey, &a.SSHKey}} {
		if f.text == "" {
			continue
		}
		ref, err := secret.Parse(f.text)
		if err != nil {
			return a, notReference(f.name)
		}
		*f.to = ref
	}
	return a, nil
}

// notReference does not repeat what is there: it may be the password itself.
func notReference(where string) error {
	return fmt.Errorf("%s: want a reference to a secret, such as env:NAME or vault:kv/db#password, never its value", where)
}

// secrets puts references where the variables have {"$secret": "..."}.
func secrets(vars map[string]any) error {
	for k, v := range vars {
		r, err := refs(v)
		if err != nil {
			return fmt.Errorf("variable %s: %w", k, err)
		}
		vars[k] = r
	}
	return nil
}

// refs replaces, at any depth of a variable, an object with the one key
// secretKey by the reference that it holds. Another key next to it is
// refused, as it would be lost.
func refs(v any) (any, error) {
	var err error
	switch x := v.(type) {
	case []any:
		for i := range x {
			if x[i], err = refs(x[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		if s, ok := x[secretKey]; ok {
			text, _ := s.(string)
			ref, err := secret.Parse(text)
			if err != nil || len(x) > 1 {
				return nil, notReference(secretKey)
			}
			return ref, nil
		}
		for k := range x {
			if x[k], err = refs(x[k]); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}
