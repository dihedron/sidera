package signin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const back = "https://sidera.example.org/login/sso/callback"

// fakeIdP is a provider of OpenID Connect that approves every sign-in, as
// alice. The tests change what it says.
type fakeIdP struct {
	*httptest.Server
	t         *testing.T
	key       *ecdsa.PrivateKey
	signer    *ecdsa.PrivateKey // key, unless a test forges
	claims    map[string]any    // of ID tokens, besides the usual ones; nil takes one away
	groups    any               // of the user's own endpoint
	challenge string
	nonce     string
	refresh   string
	n         int
	noRefresh bool
	noID      bool // in the answer to a refresh
	broken    bool
	post      bool // it wants the client's secret in the form
	refuse    bool
}

func newIdP(t *testing.T) *fakeIdP {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeIdP{t: t, key: k, signer: k, claims: map[string]any{"groups": []string{"/sidera"}, "preferred_username": "alice", "sid": "s-1"}, groups: []string{"/sidera"}}
	p.Server = httptest.NewTLSServer(p)
	t.Cleanup(p.Close)
	return p
}

func (p *fakeIdP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		if p.broken {
			say(500, nil)
			return
		}
		methods := []string{"private_key_jwt", "client_secret_basic", "client_secret_post"}
		if p.post {
			methods = methods[2:]
		}
		say(200, map[string]any{"token_endpoint_auth_methods_supported": methods, "issuer": p.URL, "jwks_uri": p.URL + "/jwks", "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"userinfo_endpoint": p.URL + "/userinfo", "authorization_response_iss_parameter_supported": true, "id_token_signing_alg_values_supported": []string{"ES256", "HS256"}})
	case "/jwks":
		say(200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, KeyID: "1", Algorithm: "ES256", Use: "sig"}}})
	case "/userinfo":
		say(200, map[string]any{"sub": "u-1", "preferred_username": "alice", "groups": p.groups})
	case "/token":
		id, secret, basic := r.BasicAuth()
		if p.post && !basic {
			id, secret = r.FormValue("client_id"), r.FormValue("client_secret")
		} else if p.post {
			id = ""
		}
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		switch {
		case p.broken:
			say(503, map[string]string{"error": "temporarily_unavailable", "error_description": "of the inside"})
			return
		case id != "sidera" || secret != "client-secret":
			say(401, map[string]string{"error": "invalid_client"})
			return
		case p.refuse,
			r.FormValue("grant_type") == "authorization_code" && (r.FormValue("code") != "good" || r.FormValue("redirect_uri") != back || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge),
			r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") != p.refresh:
			say(400, map[string]string{"error": "invalid_grant"})
			return
		}
		first := r.FormValue("grant_type") == "authorization_code"
		out := map[string]any{"access_token": "access", "token_type": "Bearer", "expires_in": 60}
		if !p.noRefresh {
			p.n++
			p.refresh = strings.Repeat("r", p.n)
			out["refresh_token"] = p.refresh
		}
		if first || !p.noID {
			c := map[string]any{}
			if first {
				c["nonce"] = p.nonce
			}
			out["id_token"] = p.sign(jose.ES256, p.signer, c)
		}
		say(200, out)
	default:
		http.NotFound(w, r)
	}
}

// sign makes a token: the usual claims, those of the provider, then more.
func (p *fakeIdP) sign(alg jose.SignatureAlgorithm, key any, more map[string]any) string {
	p.t.Helper()
	all := map[string]any{"iss": p.URL, "aud": "sidera", "sub": "u-1", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	maps.Copy(all, more)
	maps.Copy(all, p.claims)
	maps.DeleteFunc(all, func(_ string, v any) bool { return v == nil })
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: jose.JSONWebKey{Key: key, KeyID: "1"}}, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	text, err := jwt.Signed(s).Claims(all).Serialize()
	if err != nil {
		p.t.Fatal(err)
	}
	return text
}

func (p *fakeIdP) settings() OIDC {
	return OIDC{Name: "sso", Title: "Single sign-on", Allow: []string{"/sidera"}, Issuer: p.URL, ClientID: "sidera", Secret: "client-secret", Groups: "groups",
		CA: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate().Raw})}
}

func browser(t *testing.T, c OIDC) Browser {
	t.Helper()
	b, err := NewOIDC(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// visit is the browser at the provider: what it comes back with.
func (p *fakeIdP) visit(to string) url.Values {
	p.t.Helper()
	u, err := url.Parse(to)
	if err != nil {
		p.t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/authorize" || q.Get("client_id") != "sidera" || q.Get("redirect_uri") != back || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || !strings.Contains(q.Get("scope"), "openid") {
		p.t.Errorf("%s", to)
	}
	p.challenge, p.nonce = q.Get("code_challenge"), q.Get("nonce")
	return url.Values{"code": {"good"}, "state": {q.Get("state")}, "iss": {p.URL}}
}

func TestOIDC(t *testing.T) {
	p := newIdP(t)
	b := browser(t, p.settings())
	ctx := t.Context()
	to, cookie, err := b.Begin(ctx, back)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cookie, "State") || strings.Contains(to, cookie) {
		t.Error("the cookie is not sealed")
	}
	// another web server, with the same configuration, finishes it
	id, state, session, err := browser(t, p.settings()).Finish(ctx, back, cookie, p.visit(to))
	if err != nil || id.Provider != "sso" || id.Subject != "u-1" || id.Name != "alice" || !reflect.DeepEqual(id.Groups, []string{"/sidera"}) || session != "s-1" {
		t.Fatalf("%+v, %q, %v", id, session, err)
	}

	for _, noID := range []bool{false, true} {
		p.noID, p.groups = noID, "one"
		var next []byte
		if id, next, err = b.Again(ctx, state); err != nil || id.Subject != "u-1" || len(id.Groups) != 1 || reflect.DeepEqual(next, state) {
			t.Fatalf("again, without an ID token %v: %+v, %v", noID, id, err)
		}
		state = next
	}
	p.broken = true
	if _, _, err := b.Again(ctx, state); err == nil || errors.Is(err, ErrDenied) || strings.Contains(err.Error(), "of the inside") {
		t.Errorf("while it is broken: %v", err)
	}
	p.broken, p.groups = false, nil // the endpoint about the user: out of the last group
	if _, _, err := b.Again(ctx, state); !errors.Is(err, ErrDenied) {
		t.Errorf("no groups any more: %v", err)
	}
	state, _ = json.Marshal(kept{"u-1", p.refresh})
	p.noID, p.claims["groups"] = false, nil // the token
	if _, _, err := b.Again(ctx, state); !errors.Is(err, ErrDenied) {
		t.Errorf("no groups any more, in the token: %v", err)
	}
	state, _ = json.Marshal(kept{"u-1", p.refresh})
	p.claims["groups"], p.claims["sub"] = []string{"/sidera"}, "u-2"
	if _, _, err := b.Again(ctx, state); !errors.Is(err, ErrDenied) {
		t.Errorf("somebody else: %v", err)
	}
	p.refuse = true
	for _, s := range []string{string(state), "nonsense", "{}"} {
		if _, _, err := b.Again(ctx, []byte(s)); !errors.Is(err, ErrDenied) {
			t.Errorf("refused, %s: %v", s, err)
		}
	}
}

func TestOIDCSecretInTheForm(t *testing.T) {
	p := newIdP(t)
	p.post = true
	b := browser(t, p.settings())
	to, cookie, err := b.Begin(t.Context(), back)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := b.Finish(t.Context(), back, cookie, p.visit(to)); err != nil {
		t.Error(err)
	}
}

// Every way in which a sign-in can be forged, mixed up or misconfigured.
func TestOIDCRefusals(t *testing.T) {
	denied, broken := true, false
	for what, x := range map[string]struct {
		want   bool
		change func(p *fakeIdP, back url.Values, cookie *string)
	}{
		"another state":           {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Set("state", "x") }},
		"no state":                {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Del("state") }},
		"another issuer":          {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Set("iss", "https://evil.example.org") }},
		"no issuer":               {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Del("iss") }},
		"it says no":              {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Set("error", "access_denied") }},
		"another code":            {denied, func(_ *fakeIdP, b url.Values, _ *string) { b.Set("code", "stolen") }},
		"no cookie":               {denied, func(_ *fakeIdP, _ url.Values, c *string) { *c = "" }},
		"a cookie of nobody":      {denied, func(_ *fakeIdP, _ url.Values, c *string) { *c = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" }},
		"no base64":               {denied, func(_ *fakeIdP, _ url.Values, c *string) { *c = "!" }},
		"another verifier":        {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.challenge = "x" }},
		"another nonce":           {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.nonce = "x" }},
		"no nonce":                {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["nonce"] = nil }},
		"an old token":            {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["iat"] = time.Now().Add(-time.Hour).Unix() }},
		"made for another":        {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["azp"] = "other" }},
		"made for several":        {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["aud"] = []string{"sidera", "other"} }},
		"another audience":        {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["aud"] = "other" }},
		"over":                    {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["exp"] = time.Now().Add(-time.Hour).Unix() }},
		"the token's issuer":      {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["iss"] = "https://evil.example.org" }},
		"no claim of groups":      {denied, func(p *fakeIdP, _ url.Values, _ *string) { delete(p.claims, "groups") }},
		"groups that are null":    {denied, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["groups"] = json.RawMessage("null") }},
		"groups that are no list": {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.claims["groups"] = map[string]int{"a": 1} }},
		"no refresh token":        {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.noRefresh = true }},
		"broken":                  {broken, func(p *fakeIdP, _ url.Values, _ *string) { p.broken = true }},
		"another key": {broken, func(p *fakeIdP, _ url.Values, _ *string) {
			p.signer, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		}},
	} {
		t.Run(what, func(t *testing.T) {
			p := newIdP(t)
			b := browser(t, p.settings())
			to, cookie, err := b.Begin(t.Context(), back)
			if err != nil {
				t.Fatal(err)
			}
			v := p.visit(to)
			x.change(p, v, &cookie)
			id, _, _, err := b.Finish(t.Context(), back, cookie, v)
			if err == nil || errors.Is(err, ErrDenied) != x.want {
				t.Errorf("%+v, %v", id, err)
			}
		})
	}
}

func TestOIDCEnded(t *testing.T) {
	p := newIdP(t)
	b := browser(t, p.settings())
	p.claims = nil
	event := map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}}
	subject, session, err := b.Ended(t.Context(), p.sign(jose.ES256, p.key, map[string]any{"events": event, "sid": "s-1"}))
	if err != nil || subject != "u-1" || session != "s-1" {
		t.Errorf("%q, %q, %v", subject, session, err)
	}
	for what, message := range map[string]string{
		"an ID token":      p.sign(jose.ES256, p.key, map[string]any{"nonce": "x", "sid": "s-1"}),
		"with a nonce":     p.sign(jose.ES256, p.key, map[string]any{"events": event, "nonce": "x"}),
		"of nobody":        p.sign(jose.ES256, p.key, map[string]any{"events": event, "sub": nil}),
		"for another":      p.sign(jose.ES256, p.key, map[string]any{"events": event, "aud": "other"}),
		"with a known key": p.sign(jose.HS256, []byte("client-secret-that-is-long-enough"), map[string]any{"events": event}),
		"nonsense":         "nonsense",
	} {
		if _, _, err := b.Ended(t.Context(), message); err == nil {
			t.Errorf("%s is taken", what)
		}
	}
}

// The server starts while the provider is down, and works once it is up.
func TestOIDCLater(t *testing.T) {
	p := newIdP(t)
	p.broken = true
	b := browser(t, p.settings())
	if b.Name() != "sso" || b.Title() != "Single sign-on" || !reflect.DeepEqual(b.Allow(), []string{"/sidera"}) {
		t.Errorf("%+v", b)
	}
	if _, _, err := b.Begin(t.Context(), back); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("down: %v", err)
	}
	if _, _, err := b.Again(t.Context(), []byte(`{"Subject": "u-1", "Refresh": "x"}`)); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("down, again: %v", err)
	}
	if _, _, err := b.Ended(t.Context(), "x"); err == nil {
		t.Error("down, ended")
	}
	p.broken = false
	_, cookie, err := b.Begin(t.Context(), back)
	if err != nil {
		t.Fatal(err)
	}
	i := b.(*issuer)
	if _, err := i.open(cookie); err != nil {
		t.Error(err)
	}
	a, err := i.sealer()
	if err != nil {
		t.Fatal(err)
	}
	old := base64.RawURLEncoding.EncodeToString(a.Seal(nil, nil, []byte(`{"State": "x", "Until": 1}`), nil))
	if _, err := i.open(old); !errors.Is(err, ErrDenied) {
		t.Errorf("a cookie that is over: %v", err)
	}
}

func TestNewOIDC(t *testing.T) {
	good := OIDC{Name: "sso", Issuer: "https://id.example.org/realms/main", ClientID: "sidera", Secret: "x", Groups: "groups"}
	for want, change := range map[string]func(*OIDC){
		`issuer "http://x"`: func(c *OIDC) { c.Issuer = "http://x" },
		`issuer ""`:         func(c *OIDC) { c.Issuer = "" },
		"want client_id":    func(c *OIDC) { c.Secret = "" },
		"want groups":       func(c *OIDC) { c.Groups = "" },
		"no certificate":    func(c *OIDC) { c.CA = []byte("x") },
	} {
		c := good
		change(&c)
		if _, err := NewOIDC(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	for _, ok := range []string{good.Issuer, "http://localhost:8080/realms/x", "http://127.0.0.1:8080"} {
		c := good
		c.Issuer = ok
		if _, err := NewOIDC(c); err != nil {
			t.Error(err)
		}
	}
}

// Whatever a provider puts into the claims, an identity has a name and groups,
// or is refused.
func FuzzClaims(f *testing.F) {
	for _, s := range []string{`{"sub": "x", "groups": ["a"]}`, `{"groups": "a", "email": 1}`, `{"groups": null}`, `{"groups": [1]}`, `[]`, `{"preferred_username": "", "sub": "y", "groups": []}`} {
		f.Add([]byte(s))
	}
	i := &issuer{OIDC: OIDC{Name: "sso", Groups: "groups"}}
	f.Fuzz(func(t *testing.T, b []byte) {
		id, err := i.identity("u-1", func(v any) error { return json.Unmarshal(b, v) })
		if err == nil && (id.Groups == nil || id.Subject != "u-1" || id.Provider != "sso") {
			t.Errorf("%s: %+v", b, id)
		}
	})
}
