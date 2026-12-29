package serve

import (
	"cmp"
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
		OIDC *struct {
			Issuer       string   `yaml:"issuer"`
			CA           string   `yaml:"ca"`
			ClientID     string   `yaml:"client_id"`
			ClientSecret string   `yaml:"client_secret"`
			Groups       string   `yaml:"groups"`
			Scopes       []string `yaml:"scopes"`
		} `yaml:"oidc"`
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
	seen := map[string]bool{store.Local: true, store.Program: true}
	for i, p := range c.Providers {
		at := fmt.Sprintf("sign_in.providers[%d]", i)
		if !providerName.MatchString(p.Name) || seen[p.Name] {
			return fmt.Errorf("%s: name %q: want at most 32 of a-z, 0-9 and -, neither local nor program, and no name twice", at, p.Name)
		}
		seen[p.Name] = true
		at += " (" + p.Name + ")"
		if len(p.Allow) == 0 || slices.ContainsFunc(p.Allow, func(g string) bool { return strings.TrimSpace(g) == "" }) {
			return fmt.Errorf("%s: allow: want the groups whose members may use sidera: a directory has everybody in it", at)
		}
		// both are missing, or both are there: a provider is of one kind
		if (p.LDAP == nil) == (p.OIDC == nil) {
			return fmt.Errorf("%s: want either ldap or oidc, and not both", at)
		}
		title := cmp.Or(p.Title, p.Name)
		// what a provider of either kind reads from elsewhere
		secret, ca := func(what, ref string) (string, error) { return read(at+": "+what, ref) }, func(name string) ([]byte, error) {
			if name == "" {
				return nil, nil
			}
			b, err := os.ReadFile(from(dir, name))
			if err != nil {
				return nil, fmt.Errorf("%s: ca: %w", at, err)
			}
			return b, nil
		}
		var provider signin.Provider
		if l := p.LDAP; l != nil {
			password, err := secret("bind_password", l.BindPassword)
			if err != nil {
				return err
			}
			pem, err := ca(l.CA)
			if err != nil {
				return err
			}
			provider, err = signin.NewLDAP(signin.LDAP{
				Name: p.Name, Title: title, Allow: p.Allow, URL: l.URL, StartTLS: l.StartTLS, CA: pem, BindDN: l.BindDN, Password: password, Users: l.Users,
				UserFilter: cmp.Or(l.UserFilter, "(uid={username})"), ID: cmp.Or(l.ID, "entryUUID"), Groups: l.Groups, Nested: l.Nested,
			})
			if err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		} else {
			o := p.OIDC
			password, err := secret("client_secret", o.ClientSecret)
			if err != nil {
				return err
			}
			pem, err := ca(o.CA)
			if err != nil {
				return err
			}
			provider, err = signin.NewOIDC(signin.OIDC{
				Name: p.Name, Title: title, Allow: p.Allow, Issuer: o.Issuer, CA: pem, ClientID: o.ClientID, Secret: password, Groups: cmp.Or(o.Groups, "groups"), Scopes: o.Scopes,
			})
			if err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		}
		set.providers = append(set.providers, provider)
	}
	return nil
}
