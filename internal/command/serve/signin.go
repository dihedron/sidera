package serve

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/internal/serve/signin"
	"github.com/dihedron/sidera/internal/serve/store"
)

// signIn is how people sign in (.specs/sidera-sign-in.md §3).
type signIn struct {
	Local         string `yaml:"local"`
	EmergencyUser string `yaml:"emergency_user"`
	Providers     []struct {
		Name  string `yaml:"name"`
		Title string `yaml:"title"`
		LDAP  *struct {
			URL          string `yaml:"url"`
			StartTLS     bool   `yaml:"start_tls"`
			CA           string `yaml:"ca"`
			BindDN       string `yaml:"bind_dn"`
			BindPassword string `yaml:"bind_password"`
			Users        string `yaml:"users"`
			UserFilter   string `yaml:"user_filter"`
			ID           string `yaml:"id"`
			Groups       string `yaml:"groups"`
			Nested       bool   `yaml:"nested"`
		} `yaml:"ldap"`
		Allow []string `yaml:"allow"`
	} `yaml:"providers"`
}

var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// settings checks who may sign in, and takes it into set. read resolves the
// reference to a secret; files are from dir.
func (c *signIn) settings(set *settings, dir string, read func(name, ref string) (string, error)) error {
	switch c.Local {
	case "", "yes", "true":
		if c.EmergencyUser != "" {
			return errors.New("sign_in: emergency_user goes with local: emergency")
		}
	case "emergency":
		if c.EmergencyUser == "" {
			return errors.New("sign_in: local: emergency needs emergency_user, the one local user that may sign in")
		}
		if err := store.CheckName(c.EmergencyUser); err != nil {
			return fmt.Errorf("sign_in: emergency_user: %w", err)
		}
	case "no", "false":
		set.noLocal = true
	default:
		return fmt.Errorf("sign_in: local %q: want yes, no or emergency", c.Local)
	}
	set.emergency = c.EmergencyUser
	if len(c.Providers) == 0 && (set.noLocal || set.emergency != "") {
		return errors.New("sign_in: without a provider, all local users must be able to sign in")
	}
	seen := map[string]bool{store.Local: true}
	for i, p := range c.Providers {
		at := fmt.Sprintf("sign_in.providers[%d]", i)
		if !providerName.MatchString(p.Name) || seen[p.Name] {
			return fmt.Errorf("%s: name %q: want at most 32 of a-z, 0-9 and -, not local, and no name twice", at, p.Name)
		}
		seen[p.Name] = true
		at += " (" + p.Name + ")"
		if len(p.Allow) == 0 || slices.ContainsFunc(p.Allow, func(g string) bool { return strings.TrimSpace(g) == "" }) {
			return fmt.Errorf("%s: allow: want the groups whose members may use sidera: a directory has everybody in it", at)
		}
		if p.LDAP == nil {
			return fmt.Errorf("%s: want ldap", at)
		}
		password, err := read(at+": bind_password", p.LDAP.BindPassword)
		if err != nil {
			return err
		}
		l := signin.LDAP{
			Name: p.Name, Title: p.Title, Allow: p.Allow, URL: p.LDAP.URL, StartTLS: p.LDAP.StartTLS, BindDN: p.LDAP.BindDN, Password: password,
			Users: p.LDAP.Users, UserFilter: p.LDAP.UserFilter, ID: p.LDAP.ID, Groups: p.LDAP.Groups, Nested: p.LDAP.Nested,
		}
		if l.Title == "" {
			l.Title = p.Name
		}
		if l.UserFilter == "" {
			l.UserFilter = "(uid={username})"
		}
		if l.ID == "" {
			l.ID = "entryUUID"
		}
		if p.LDAP.CA != "" {
			if l.CA, err = os.ReadFile(from(dir, p.LDAP.CA)); err != nil {
				return fmt.Errorf("%s: ca: %w", at, err)
			}
		}
		provider, err := signin.NewLDAP(l)
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		set.providers = append(set.providers, provider)
	}
	return nil
}
