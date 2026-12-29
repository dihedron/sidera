package signin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-ldap/ldap/v3"

	"github.com/dihedron/sidera/internal/serve/store"
)

const (
	ldapTimeout = 10 * time.Second // of each question
	maxGroups   = 1000             // of one person
)

// LDAP says where a directory is, and how people are found in it.
type LDAP struct {
	Name, Title string
	Allow       []string
	URL         string // ldaps://, or ldap:// with StartTLS
	StartTLS    bool
	CA          []byte // PEM; nil: the CAs of the system
	BindDN      string // the service account that searches
	Password    string
	Users       string // the base that people are under
	UserFilter  string // with {username}
	ID          string // the attribute that is never given to somebody else
	Groups      string // the base that groups are under
	Nested      bool   // a group in a group counts
}

// directory is a Password that asks an LDAP directory.
type directory struct {
	LDAP
	tls *tls.Config
}

// NewLDAP checks the settings of a directory. It does not connect: the server
// starts, for the emergency user, while the directory is down.
func NewLDAP(c LDAP) (Password, error) {
	u, err := url.Parse(c.URL)
	switch {
	case err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || strings.Trim(u.Path, "/") != "":
		return nil, fmt.Errorf("url %q: want ldaps://HOST or ldaps://HOST:PORT", c.URL)
	case u.Scheme != "ldaps" && (u.Scheme != "ldap" || !c.StartTLS):
		return nil, fmt.Errorf("url %q: want ldaps://, or ldap:// with start_tls: passwords go over it", c.URL)
	case u.Scheme == "ldaps" && c.StartTLS:
		return nil, errors.New("start_tls is for ldap://: ldaps:// has TLS from the start")
	case c.BindDN == "" || c.Password == "":
		return nil, errors.New("want bind_dn and bind_password, of an account that may search")
	case c.Users == "" || c.Groups == "":
		return nil, errors.New("want users and groups, where the directory has them")
	case !strings.Contains(c.UserFilter, "{username}"):
		return nil, fmt.Errorf("user_filter %q: want {username} in it, as in (uid={username})", c.UserFilter)
	case c.ID == "":
		return nil, errors.New("want id, the attribute that is never given to somebody else")
	}
	if _, err := ldap.CompileFilter(filter(c.UserFilter, "x")); err != nil {
		return nil, fmt.Errorf("user_filter %q: %w", c.UserFilter, err)
	}
	for what, dn := range map[string]string{"bind_dn": c.BindDN, "users": c.Users, "groups": c.Groups} {
		if _, err := ldap.ParseDN(dn); err != nil {
			return nil, fmt.Errorf("%s %q: %w", what, dn, err)
		}
	}
	t := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	if c.CA != nil {
		t.RootCAs = x509.NewCertPool()
		if !t.RootCAs.AppendCertsFromPEM(c.CA) {
			return nil, errors.New("ca: no certificate in it")
		}
	}
	return &directory{c, t}, nil
}

func (d *directory) Name() string    { return d.LDAP.Name }
func (d *directory) Title() string   { return d.LDAP.Title }
func (d *directory) Allow() []string { return d.LDAP.Allow }

// filter puts a name into a filter, in which it is text whatever it holds.
func filter(f, username string) string {
	return strings.ReplaceAll(f, "{username}", ldap.EscapeFilter(username))
}

// connect gives a connection that is bound as the service account, and ends
// with ctx.
func (d *directory) connect(ctx context.Context) (*ldap.Conn, func(), error) {
	if err := ctx.Err(); err != nil { // AfterFunc below may come too late for it
		return nil, nil, err
	}
	c, err := ldap.DialURL(d.URL, ldap.DialWithTLSConfig(d.tls), ldap.DialWithDialer(&net.Dialer{Timeout: ldapTimeout}))
	if err != nil {
		return nil, nil, fmt.Errorf("ldap %s: %w", d.LDAP.Name, err)
	}
	c.SetTimeout(ldapTimeout)
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	end := func() {
		stop()
		_ = c.Close()
	}
	if d.StartTLS {
		if err := c.StartTLS(d.tls); err != nil {
			end()
			return nil, nil, fmt.Errorf("ldap %s: StartTLS: %w", d.LDAP.Name, err)
		}
	}
	if err := c.Bind(d.BindDN, d.Password); err != nil {
		end()
		return nil, nil, fmt.Errorf("ldap %s: the bind of the service account: %w", d.LDAP.Name, err)
	}
	return c, end, nil
}

// SignIn finds the person as the service account, and binds as them. Nobody of
// that name, and more than one, are refused after the same work as a wrong
// password.
func (d *directory) SignIn(ctx context.Context, name, password string) (store.Identity, []byte, error) {
	// LDAP takes an empty password for an anonymous bind, and says yes
	if !CheckName(name) || password == "" {
		return store.Identity{}, nil, ErrDenied
	}
	c, end, err := d.connect(ctx)
	if err != nil {
		return store.Identity{}, nil, err
	}
	defer end()
	dn, id, err := d.find(c, name)
	if errors.Is(err, ErrDenied) {
		_ = c.Bind("cn=sidera-nobody,"+d.Users, password)
		return id, nil, err
	}
	if err != nil {
		return id, nil, err
	}
	if err := c.Bind(dn, password); err != nil {
		if ldap.IsErrorAnyOf(err, ldap.LDAPResultInvalidCredentials, ldap.LDAPResultInappropriateAuthentication, ldap.LDAPResultUnwillingToPerform,
			ldap.LDAPResultInsufficientAccessRights, ldap.LDAPResultConstraintViolation) {
			return id, nil, ErrDenied
		}
		return id, nil, fmt.Errorf("ldap %s: the bind of the person: %w", d.LDAP.Name, err)
	}
	// the person may not be allowed to see the groups
	if err := c.Bind(d.BindDN, d.Password); err != nil {
		return id, nil, fmt.Errorf("ldap %s: the bind of the service account: %w", d.LDAP.Name, err)
	}
	return d.whole(c, dn, id)
}

// whole adds the groups to an identity, and gives the state for Again.
func (d *directory) whole(c *ldap.Conn, dn string, id store.Identity) (store.Identity, []byte, error) {
	var err error
	if id.Groups, err = d.groups(c, dn); err != nil {
		return id, nil, err
	}
	state, err := json.Marshal(id.Name)
	return id, state, err
}

// Again looks for the person by name, without a password. The name may be
// somebody else's by now: the identity says whose it is.
func (d *directory) Again(ctx context.Context, state []byte) (store.Identity, []byte, error) {
	var name string
	if err := json.Unmarshal(state, &name); err != nil || !CheckName(name) {
		return store.Identity{}, nil, ErrDenied
	}
	c, end, err := d.connect(ctx)
	if err != nil {
		return store.Identity{}, nil, err
	}
	defer end()
	dn, id, err := d.find(c, name)
	if err != nil {
		return id, nil, err
	}
	return d.whole(c, dn, id)
}

// find gives the one entry of a name; ErrDenied for none and for several.
func (d *directory) find(c *ldap.Conn, name string) (dn string, id store.Identity, err error) {
	res, err := c.Search(ldap.NewSearchRequest(d.Users, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
		2, int(ldapTimeout.Seconds()), false, filter(d.UserFilter, name), []string{d.ID}, nil))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) || err == nil && len(res.Entries) != 1 {
		return "", id, ErrDenied
	}
	if err != nil {
		return "", id, fmt.Errorf("ldap %s: the search of a person: %w", d.LDAP.Name, err)
	}
	e := res.Entries[0]
	subject := text(d.ID, e.GetEqualFoldRawAttributeValue(d.ID))
	if subject == "" {
		return "", id, fmt.Errorf("ldap %s: %s has no attribute %s that the service account may read", d.LDAP.Name, e.DN, d.ID)
	}
	return e.DN, store.Identity{Provider: d.LDAP.Name, Subject: subject, Name: name}, nil
}

// text is the value of an identifier as text, in hexadecimal if it is binary,
// as the objectGUID of Active Directory always is.
func text(attribute string, b []byte) string {
	if !strings.EqualFold(attribute, "objectGUID") && utf8.Valid(b) && !slices.Contains(b, 0) {
		return string(b)
	}
	return hex.EncodeToString(b)
}

// groups are the names (cn) of the groups that have dn as a member, and with
// Nested of those that have these groups, and so on. More than maxGroups are
// an error: a list that is cut short would take roles away.
func (d *directory) groups(c *ldap.Conn, dn string) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for level := []string{dn}; len(level) > 0; {
		var f strings.Builder
		for _, m := range level {
			m = ldap.EscapeFilter(m)
			f.WriteString("(member=" + m + ")(uniqueMember=" + m + ")")
		}
		res, err := c.Search(ldap.NewSearchRequest(d.Groups, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
			maxGroups+1, int(ldapTimeout.Seconds()), false, "(|"+f.String()+")", []string{"cn"}, nil))
		if err != nil {
			return nil, fmt.Errorf("ldap %s: the search of the groups: %w", d.LDAP.Name, err)
		}
		level = nil
		for _, e := range res.Entries {
			if k := strings.ToLower(e.DN); !seen[k] {
				seen[k] = true
				names = append(names, e.GetEqualFoldAttributeValues("cn")...)
				level = append(level, e.DN)
			}
		}
		if len(seen) > maxGroups {
			return nil, fmt.Errorf("ldap %s: more than %d groups of one person", d.LDAP.Name, maxGroups)
		}
		if !d.Nested {
			break
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
