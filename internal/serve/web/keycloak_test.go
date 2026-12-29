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
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/dihedron/sidera/internal/serve/signin"
)

// keycloak is a real provider, which test/lab/signin/keycloak.sh starts.
type keycloak struct {
	*site
	url   string
	admin *http.Client
}

// ask sends a request to the administration of the realm; out may be nil.
func (k *keycloak) ask(method, path string, in, out any) {
	k.t.Helper()
	b, err := json.Marshal(in)
	k.do(err)
	r, err := http.NewRequestWithContext(k.t.Context(), method, k.url+"/admin/realms/main"+path, bytes.NewReader(b))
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

// signInThere goes to the provider, and fills in its form.
func (v *visitor) signInThere(name, password string) (int, string) {
	v.t.Helper()
	_, page := v.get("/login/sso")
	form := regexp.MustCompile(`<form[^>]* action="([^"]+)"`).FindStringSubmatch(page)
	if form == nil {
		v.t.Fatalf("no form at the provider:\n%s", page)
	}
	return v.read(v.c.PostForm(html.UnescapeString(form[1]), url.Values{"username": {name}, "password": {password}}))
}

func TestKeycloak(t *testing.T) {
	at := os.Getenv("SERVE_TEST_KEYCLOAK")
	if at == "" {
		t.Skip("run test/lab/signin/keycloak.sh test")
	}
	p, err := signin.NewOIDC(signin.OIDC{Name: "sso", Title: "Single sign-on", Allow: []string{"/sidera"}, Issuer: at + "/realms/main", ClientID: "sidera", Secret: os.Getenv("SERVE_TEST_KEYCLOAK_SECRET"), Groups: "groups"})
	w := newSite(t)
	w.do(err)
	o := Options{Store: w.s, Account: w.account, Development: true, Providers: []signin.Provider{p}, NoLocal: true, Log: w.log()}
	h, err := New(o)
	w.do(err)
	// at the address that the realm knows
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:55781")
	w.do(err)
	server := &httptest.Server{Listener: l, Config: &http.Server{Handler: h, ReadHeaderTimeout: time.Second}}
	server.Start()
	t.Cleanup(server.Close)
	w.url = server.URL

	k := &keycloak{site: w, url: at, admin: (&clientcredentials.Config{
		ClientID: "admin-cli", TokenURL: at + "/realms/master/protocol/openid-connect/token", AuthStyle: oauth2.AuthStyleInParams,
		EndpointParams: url.Values{"grant_type": {"password"}, "username": {"admin"}, "password": {os.Getenv("SERVE_TEST_KEYCLOAK_ADMIN")}},
	}).Client(t.Context())}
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
