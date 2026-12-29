package web

import (
	"bytes"
	"encoding/json"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/dihedron/sidera/internal/serve/signin"
)

// keycloak is a real provider, which test/lab/signin/keycloak.sh starts.
type keycloak struct {
	*site
	url, realm string
	admin      *http.Client
}

// ask sends a request to the administration of the realm; out may be nil.
func (k *keycloak) ask(method, path string, in, out any) {
	k.t.Helper()
	b, err := json.Marshal(in)
	k.do(err)
	r, err := http.NewRequestWithContext(k.t.Context(), method, k.url+"/admin/realms/"+k.realm+path, bytes.NewReader(b))
	k.do(err)
	r.Header.Set("Content-Type", "application/json")
	a, err := k.admin.Do(r)
	k.do(err)
	defer func() { _ = a.Body.Close() }()
	if a.StatusCode >= 300 {
		k.t.Fatalf("%s %s: %s", method, path, a.Status)
	}
	if out != nil {
		k.do(json.NewDecoder(a.Body).Decode(out))
	}
}

// id is that of the user or the group with a name.
func (k *keycloak) id(kind, name string) string {
	k.t.Helper()
	query := "?exact=true&search="
	if kind == "users" {
		query = "?exact=true&username="
	}
	var found []struct{ ID string }
	k.ask(http.MethodGet, "/"+kind+query+name, nil, &found)
	if len(found) != 1 {
		k.t.Fatalf("%d %s called %s", len(found), kind, name)
	}
	return found[0].ID
}

var (
	formPattern   = regexp.MustCompile(`(?i)<form[^>]* action="([^"]+)"`)
	hiddenPattern = regexp.MustCompile(`(?i)<input type="hidden" name="([^"]+)" value="([^"]*)"`)
	brokerPattern = regexp.MustCompile(`href="([^"]+/broker/partner/login[^"]*)"`)
)

// first is what a pattern finds in a page, as a browser reads it.
func (v *visitor) first(pattern *regexp.Regexp, page string) string {
	v.t.Helper()
	m := pattern.FindStringSubmatch(page)
	if m == nil {
		v.t.Fatalf("no %s in the page:\n%s", pattern, page)
	}
	return html.UnescapeString(m[1])
}

// signInThere goes to the provider, and fills in its form.
func (v *visitor) signInThere(name, password string) (int, string) {
	v.t.Helper()
	_, page := v.get("/login/sso")
	return v.read(v.c.PostForm(v.first(formPattern, page), url.Values{"username": {name}, "password": {password}}))
}

// signInAtPartner goes to the provider, and from there to the one that it is the
// broker of, whose answer in SAML comes in a form that a script would send.
func (v *visitor) signInAtPartner(name, password string) (int, string) {
	v.t.Helper()
	_, page := v.get("/login/sso")
	to, err := url.Parse(v.first(brokerPattern, page))
	v.do(err)
	at, err := url.Parse(os.Getenv("SERVE_TEST_KEYCLOAK"))
	v.do(err)
	_, page = v.read(v.c.Get(at.ResolveReference(to).String()))
	if name != "" { // else they are signed in there
		_, page = v.read(v.c.PostForm(v.first(formPattern, page), url.Values{"username": {name}, "password": {password}}))
	}
	answer := url.Values{}
	for _, m := range hiddenPattern.FindAllStringSubmatch(page, -1) {
		answer.Set(m[1], html.UnescapeString(m[2]))
	}
	if !answer.Has("SAMLResponse") {
		v.t.Fatalf("no answer in SAML:\n%s", page)
	}
	return v.read(v.c.PostForm(v.first(formPattern, page), answer))
}

// atKeycloak is a site with two web servers that take turns, as behind a load
// balancer, whose people are in the provider.
func atKeycloak(t *testing.T) (*site, *keycloak) {
	t.Helper()
	at := os.Getenv("SERVE_TEST_KEYCLOAK")
	if at == "" {
		t.Skip("run test/lab/signin/keycloak.sh test")
	}
	p, err := signin.NewOIDC(signin.OIDC{Name: "sso", Title: "Single sign-on", Allow: []string{"/sidera"}, Issuer: at + "/realms/main", ClientID: "sidera", Secret: os.Getenv("SERVE_TEST_KEYCLOAK_SECRET"), Groups: "groups"})
	w := newSite(t)
	w.do(err)
	var servers [2]http.Handler
	for i := range servers {
		servers[i], err = New(Options{Store: w.s, Account: w.account, Development: true, Providers: []signin.Provider{p}, NoLocal: true, Log: w.log()})
		w.do(err)
	}
	var turn atomic.Uint64
	h := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { servers[turn.Add(1)%2].ServeHTTP(rw, r) })
	// at the address that the realm knows
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:55781")
	w.do(err)
	server := &httptest.Server{Listener: l, Config: &http.Server{Handler: h, ReadHeaderTimeout: time.Second}}
	server.Start()
	t.Cleanup(server.Close)
	w.url = server.URL

	return w, &keycloak{site: w, url: at, realm: "main", admin: (&clientcredentials.Config{
		ClientID: "admin-cli", TokenURL: at + "/realms/master/protocol/openid-connect/token", AuthStyle: oauth2.AuthStyleInParams,
		EndpointParams: url.Values{"grant_type": {"password"}, "username": {"admin"}, "password": {os.Getenv("SERVE_TEST_KEYCLOAK_ADMIN")}},
	}).Client(t.Context())}
}

func TestKeycloak(t *testing.T) {
	w, k := atKeycloak(t)
	alice, group, ops := k.id("users", "alice"), k.id("groups", "sidera"), k.id("groups", "ops")

	w.visitor().want("in none of the groups", 403, "Sign in to sidera")(w.visitor().signInThere("eve", "eve-password"))
	v := w.visitor()
	v.want("in one of them", 200, "alice (sso)")(v.signInThere("alice", "alice-password"))
	w.later()
	v.want("asked again", 200, "alice (sso)")(v.get("/"))
	w.later()
	v.want("with the token that the last answer brought", 200, "alice (sso)")(v.get("/"))

	other := w.visitor()
	other.want("from another browser", 200, "alice (sso)")(other.signInThere("alice", "alice-password"))
	k.ask(http.MethodPost, "/users/"+alice+"/logout", nil, nil)
	// without later: the provider has told us
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, first := v.get("/")
		_, second := other.get("/")
		if strings.Contains(first, "Sign in to sidera") && strings.Contains(second, "Sign in to sidera") {
			break
		}
		if time.Now().After(until) {
			t.Fatal("sessions go on after the provider ended them")
		}
	}

	v = w.visitor()
	v.want("back", 200, "alice (sso)")(v.signInThere("alice", "alice-password"))
	k.ask(http.MethodDelete, "/users/"+alice+"/groups/"+group, nil, nil)
	w.later()
	v.want("out of the group", 200, "Sign in to sidera")(v.get("/"))

	k.ask(http.MethodPut, "/users/"+alice+"/groups/"+group, nil, nil)
	k.ask(http.MethodDelete, "/users/"+alice+"/groups/"+ops, nil, nil)
	v = w.visitor()
	v.want("in it again", 200, "alice (sso)")(v.signInThere("alice", "alice-password"))
	k.ask(http.MethodDelete, "/users/"+alice+"/groups/"+group, nil, nil)
	w.later()
	v.want("out of the last one", 200, "Sign in to sidera")(v.get("/")) // Keycloak sends no claim

	k.ask(http.MethodPut, "/users/"+alice+"/groups/"+group, nil, nil)
	v = w.visitor()
	v.want("in it once more", 200, "alice (sso)")(v.signInThere("alice", "alice-password"))
	k.ask(http.MethodPut, "/users/"+alice, map[string]any{"enabled": false}, nil)
	w.later()
	v.want("disabled", 200, "Sign in to sidera")(v.get("/"))
}

// TestKeycloakBroker signs in somebody whom only a provider of SAML knows.
func TestKeycloakBroker(t *testing.T) {
	w, k := atKeycloak(t)
	k.realm = "partner"
	bob, staff := k.id("users", "bob"), k.id("groups", "staff")

	v := w.visitor()
	v.want("through the broker", 200, "(sso)")(v.signInAtPartner("bob", "bob-password"))
	k.ask(http.MethodDelete, "/users/"+bob+"/groups/"+staff, nil, nil)
	w.later()
	// the broker does not ask the partner again before the next sign-in
	v.want("out of the group at the partner", 200, "(sso)")(v.get("/"))
	v.want("the next sign-in", 403, "Sign in to sidera")(w.visitor().signInAtPartner("bob", "bob-password"))
	w.later()
	v.want("which the broker has learnt from", 200, "Sign in to sidera")(v.get("/"))
}
