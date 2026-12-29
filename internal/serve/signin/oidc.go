package signin

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/dihedron/sidera/internal/serve/store"
)

const (
	oidcTimeout = 10 * time.Second // of each question
	// SignInLife is how long a person may take at the provider.
	SignInLife = 10 * time.Minute
	tokenAge   = 5 * time.Minute // of an ID token that comes from a sign-in
)

// signed are the algorithms that an ID token may be signed with: those with a
// key that only the provider has.
var signed = []string{oidc.RS256, oidc.RS384, oidc.RS512, oidc.PS256, oidc.PS384, oidc.PS512, oidc.ES256, oidc.ES384, oidc.ES512, oidc.EdDSA}

// OIDC says where a provider of OpenID Connect is, and as whom it knows us.
type OIDC struct {
	Name, Title string
	Allow       []string
	Issuer      string // https://
	CA          []byte // PEM; nil: the CAs of the system
	ClientID    string
	Secret      string
	Groups      string // the claim with the groups
	Scopes      []string
}

// issuer is a Browser that speaks OpenID Connect.
type issuer struct {
	OIDC
	client *http.Client

	mu       sync.Mutex
	provider *oidc.Provider // once it has been reached
	issParam bool           // it says who it is when the browser comes back
	style    oauth2.AuthStyle
}

// NewOIDC checks the settings of a provider. It does not connect: the server
// starts, for the emergency user, while the provider is down.
func NewOIDC(c OIDC) (Browser, error) {
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, fmt.Errorf("issuer %q: want an https:// address, as the provider writes it", c.Issuer)
	}
	if c.ClientID == "" || c.Secret == "" {
		return nil, errors.New("want client_id and client_secret, of a confidential client")
	}
	if c.Groups == "" {
		return nil, errors.New("want groups, the claim that has them")
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CA != nil {
		t.RootCAs = x509.NewCertPool()
		if !t.RootCAs.AppendCertsFromPEM(c.CA) {
			return nil, errors.New("ca: no certificate in it")
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = t
	return &issuer{OIDC: c, client: &http.Client{Transport: tr, Timeout: oidcTimeout}}, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (i *issuer) Name() string    { return i.OIDC.Name }
func (i *issuer) Title() string   { return i.OIDC.Title }
func (i *issuer) Allow() []string { return i.OIDC.Allow }

// with is ctx with our HTTP client, for both libraries.
func (i *issuer) with(ctx context.Context) context.Context { return oidc.ClientContext(ctx, i.client) }

// reach gives the provider, which is asked for its addresses and keys once.
func (i *issuer) reach(ctx context.Context) (*oidc.Provider, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.provider != nil {
		return i.provider, nil
	}
	p, err := oidc.NewProvider(i.with(ctx), i.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc %s: %w", i.OIDC.Name, err)
	}
	var meta struct {
		Iss     bool     `json:"authorization_response_iss_parameter_supported"`
		Methods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := p.Claims(&meta); err != nil {
		return nil, fmt.Errorf("oidc %s: %w", i.OIDC.Name, err)
	}
	i.provider, i.issParam = p, meta.Iss
	// not left to the library, which tries both and gives the second answer: a
	// person who is refused would look like a secret that is wrong
	i.style = oauth2.AuthStyleInHeader // the default of the standard
	if len(meta.Methods) > 0 && !slices.Contains(meta.Methods, "client_secret_basic") {
		i.style = oauth2.AuthStyleInParams
	}
	return p, nil
}

func (i *issuer) oauth(p *oidc.Provider, callback string) *oauth2.Config {
	at := p.Endpoint()
	at.AuthStyle = i.style
	return &oauth2.Config{ClientID: i.ClientID, ClientSecret: i.Secret, Endpoint: at, RedirectURL: callback, Scopes: append([]string{oidc.ScopeOpenID, "profile"}, i.Scopes...)}
}

// begun is what the cookie keeps while a person is at the provider.
type begun struct {
	State, Nonce, Verifier string
	Until                  int64
}

// sealer encrypts the cookie. All web servers have the client's secret, and
// nobody else but the provider: no other key is needed.
func (i *issuer) sealer() (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, []byte(i.Secret), nil, "sidera sign-in "+i.OIDC.Name, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

func (i *issuer) Begin(ctx context.Context, callback string) (to, cookie string, err error) {
	p, err := i.reach(ctx)
	if err != nil {
		return "", "", err
	}
	b := begun{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Until: time.Now().Add(SignInLife).Unix()}
	plain, err := json.Marshal(b)
	if err != nil {
		return "", "", err
	}
	a, err := i.sealer()
	if err != nil {
		return "", "", err
	}
	cookie = base64.RawURLEncoding.EncodeToString(a.Seal(nil, nil, plain, nil)) //nolint:gosec // this AEAD makes a random nonce itself, and wants none
	return i.oauth(p, callback).AuthCodeURL(b.State, oidc.Nonce(b.Nonce), oauth2.S256ChallengeOption(b.Verifier)), cookie, nil
}

// open reads the cookie of a sign-in that has begun; ErrDenied if it is not
// ours, or too old.
func (i *issuer) open(cookie string) (b begun, err error) {
	a, err := i.sealer()
	if err != nil {
		return b, err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil {
		return b, ErrDenied
	}
	plain, err := a.Open(nil, nil, sealed, nil)
	if err != nil || json.Unmarshal(plain, &b) != nil || time.Now().Unix() > b.Until {
		return b, ErrDenied
	}
	return b, nil
}

func same(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// refused is ErrDenied with the reason, which is for the log.
func (i *issuer) refused(why string) error {
	return fmt.Errorf("oidc %s: %s: %w", i.OIDC.Name, why, ErrDenied)
}

func (i *issuer) Finish(ctx context.Context, callback, cookie string, back url.Values) (id store.Identity, state []byte, session string, err error) {
	b, err := i.open(cookie)
	if err != nil {
		return id, nil, "", err
	}
	p, err := i.reach(ctx)
	if err != nil {
		return id, nil, "", err
	}
	switch {
	case !same(b.State, back.Get("state")):
		return id, nil, "", i.refused("another state")
	case (back.Has("iss") || i.issParam) && back.Get("iss") != i.Issuer:
		return id, nil, "", i.refused("the browser comes from another issuer")
	case back.Get("error") != "":
		return id, nil, "", i.refused(fmt.Sprintf("the provider says %.100q", back.Get("error")))
	}
	tok, err := i.oauth(p, callback).Exchange(i.with(ctx), back.Get("code"), oauth2.VerifierOption(b.Verifier))
	if err != nil {
		return id, nil, "", i.answer("the exchange of the code", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	t, err := i.verify(ctx, p, raw)
	if err != nil {
		return id, nil, "", err
	}
	if !same(b.Nonce, t.Nonce) || time.Since(t.IssuedAt) > tokenAge {
		return id, nil, "", i.refused("an ID token of another sign-in")
	}
	var c struct {
		SID string `json:"sid"`
	}
	if err := t.Claims(&c); err != nil {
		return id, nil, "", err
	}
	if id, err = i.identity(t.Subject, t.Claims); err != nil {
		return id, nil, "", err
	}
	if tok.RefreshToken == "" {
		return id, nil, "", fmt.Errorf("oidc %s: the provider gave no refresh token, without which nobody can be asked for again: it may want a scope for it, such as offline_access", i.OIDC.Name)
	}
	state, err = json.Marshal(kept{t.Subject, tok.RefreshToken})
	return id, state, c.SID, err
}

// answer is the error of a request for tokens: ErrDenied if the provider does
// not want this person any more, or this code.
func (i *issuer) answer(what string, err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
		return i.refused(what)
	}
	if errors.As(err, &re) { // its text has the whole answer
		return fmt.Errorf("oidc %s: %s: status %d, %.100q", i.OIDC.Name, what, re.Response.StatusCode, re.ErrorCode)
	}
	return fmt.Errorf("oidc %s: %s: %w", i.OIDC.Name, what, err)
}

// verify checks the signature, the issuer, the audience and the time of a token.
func (i *issuer) verify(ctx context.Context, p *oidc.Provider, raw string) (*oidc.IDToken, error) {
	t, err := p.VerifierContext(i.with(ctx), &oidc.Config{ClientID: i.ClientID, SupportedSigningAlgs: signed}).Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("oidc %s: the token: %w", i.OIDC.Name, err)
	}
	var c struct {
		AZP string `json:"azp"`
	}
	if err := t.Claims(&c); err != nil {
		return nil, err
	}
	if c.AZP != "" && c.AZP != i.ClientID || c.AZP == "" && len(t.Audience) > 1 {
		return nil, i.refused("a token made for another client")
	}
	return t, nil
}

// identity reads the name and the groups. It is ErrDenied without a claim of
// groups: Keycloak leaves it out for somebody who is in none, and that must end
// the sessions of who has left the last one. It looks the same when the provider
// was never told to add the claim, so the error names both.
func (i *issuer) identity(subject string, claims func(any) error) (store.Identity, error) {
	id := store.Identity{Provider: i.OIDC.Name, Subject: subject}
	var c map[string]json.RawMessage
	if err := claims(&c); err != nil {
		return id, fmt.Errorf("oidc %s: %w", i.OIDC.Name, err)
	}
	for _, name := range []string{"preferred_username", "email", "sub"} {
		if err := json.Unmarshal(c[name], &id.Name); err == nil && id.Name != "" {
			break
		}
	}
	var one string
	switch raw := c[i.Groups]; {
	case raw == nil || string(raw) == "null":
		return id, i.refused(fmt.Sprintf("no claim %q in the token: the person is in no group, or the provider was not told to add the claim", i.Groups))
	case json.Unmarshal(raw, &id.Groups) == nil && id.Groups != nil:
	case json.Unmarshal(raw, &one) == nil && one != "":
		id.Groups = []string{one}
	default:
		return id, fmt.Errorf("oidc %s: the claim %q is no list of groups", i.OIDC.Name, i.Groups)
	}
	return id, nil
}

// kept is the state of a session.
type kept struct{ Subject, Refresh string }

// Again uses the refresh token, which most providers give a successor for. The
// groups come from the new ID token, or if there is none from the endpoint
// that tells about the user.
func (i *issuer) Again(ctx context.Context, state []byte) (id store.Identity, next []byte, err error) {
	var k kept
	if err := json.Unmarshal(state, &k); err != nil || k.Refresh == "" {
		return id, nil, ErrDenied
	}
	p, err := i.reach(ctx)
	if err != nil {
		return id, nil, err
	}
	source := i.oauth(p, "").TokenSource(i.with(ctx), &oauth2.Token{RefreshToken: k.Refresh})
	tok, err := source.Token()
	if err != nil {
		return id, nil, i.answer("the refresh token", err)
	}
	subject, claims := "", (func(any) error)(nil)
	if raw, _ := tok.Extra("id_token").(string); raw != "" {
		t, err := i.verify(ctx, p, raw)
		if err != nil {
			return id, nil, err
		}
		subject, claims = t.Subject, t.Claims
	} else {
		u, err := p.UserInfo(i.with(ctx), oauth2.StaticTokenSource(tok))
		if err != nil {
			return id, nil, fmt.Errorf("oidc %s: %w", i.OIDC.Name, err)
		}
		subject, claims = u.Subject, u.Claims
	}
	if subject != k.Subject {
		return id, nil, i.refused("the refresh token of somebody else")
	}
	if id, err = i.identity(subject, claims); err != nil {
		return id, nil, err
	}
	next, err = json.Marshal(kept{subject, tok.RefreshToken}) // the old one if there is no new one
	return id, next, err
}

// Ended checks a logout token (OpenID Connect Back-Channel Logout 1.0, §2.6).
func (i *issuer) Ended(ctx context.Context, message string) (subject, session string, err error) {
	p, err := i.reach(ctx)
	if err != nil {
		return "", "", err
	}
	t, err := i.verify(ctx, p, message)
	if err != nil {
		return "", "", err
	}
	var c struct {
		SID    string                     `json:"sid"`
		Nonce  *string                    `json:"nonce"`
		Events map[string]json.RawMessage `json:"events"`
	}
	// a nonce would make it an ID token, which is no order to sign out
	if err := t.Claims(&c); err != nil || c.Nonce != nil || c.Events["http://schemas.openid.net/event/backchannel-logout"] == nil || c.SID == "" && t.Subject == "" {
		return "", "", i.refused("no logout token")
	}
	return t.Subject, c.SID, nil
}
