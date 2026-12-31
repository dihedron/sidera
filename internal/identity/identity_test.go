package identity

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// agent is a Workload API whose caller has the identities ids.
type agent struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	ids  []string
	sign jose.Signer
}

func (a *agent) FetchJWTSVID(ctx context.Context, r *workload.JWTSVIDRequest) (*workload.JWTSVIDResponse, error) {
	if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("workload.spiffe.io")) == 0 {
		return nil, status.Error(codes.InvalidArgument, "security header missing from request")
	}
	out := &workload.JWTSVIDResponse{}
	for _, id := range a.ids {
		if r.GetSpiffeId() != "" && r.GetSpiffeId() != id {
			continue
		}
		s, err := jwt.Signed(a.sign).Claims(jwt.Claims{Subject: id, Audience: r.GetAudience(), Expiry: jwt.NewNumericDate(time.Now().Add(time.Minute))}).Serialize()
		if err != nil {
			return nil, err
		}
		out.Svids = append(out.Svids, &workload.JWTSVID{SpiffeId: id, Svid: s})
	}
	if len(out.GetSvids()) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	return out, nil
}

// serve starts a, and gives the address of its socket.
func (a *agent) serve(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if a.sign, err = jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "s")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	workload.RegisterSpiffeWorkloadAPIServer(s, a)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return "unix://" + path
}

func TestToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an agent has no such socket there")
	}
	const ann, web = "spiffe://example.org/controller/y/ann", "spiffe://example.org/web"
	for name, c := range map[string]struct {
		ids       []string
		id        string
		want, err string
	}{
		"one":           {ids: []string{ann}, want: ann},
		"the named one": {ids: []string{web, ann}, id: ann, want: ann},
		"none":          {err: "has no identity for user "},
		"several":       {ids: []string{web, ann}, err: "name one in identity.id: " + web + ", " + ann},
		"not that one":  {ids: []string{web}, id: ann, err: "has no identity for user "},
		"not an ID":     {ids: []string{web}, id: "ann", err: "identity.id"},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := SPIFFE{Socket: (&agent{ids: c.ids}).serve(t), ID: c.id}.Source()(t.Context(), "openbao")
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("%v, want %s", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tok, err := jwt.ParseSigned(string(b), []jose.SignatureAlgorithm{jose.ES256})
			if err != nil {
				t.Fatal(err)
			}
			var got jwt.Claims
			if err := tok.UnsafeClaimsWithoutVerification(&got); err != nil || got.Subject != c.want || !got.Audience.Contains("openbao") || len(got.Audience) != 1 {
				t.Fatalf("%+v, %v", got, err)
			}
		})
	}
}

func TestNoAgent(t *testing.T) {
	if (SPIFFE{}).Source() != nil {
		t.Error("a source without a socket")
	}
	const socket = "unix:///nobody/has/this.sock"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := (SPIFFE{Socket: socket}).Source()(ctx, "openbao"); err == nil || !strings.Contains(err.Error(), "the SPIFFE agent at "+socket) || ctx.Err() != nil {
		t.Errorf("%v", err)
	}
}

func TestCheck(t *testing.T) {
	for s, want := range map[SPIFFE]string{
		{}:                             "",
		{Socket: "unix:///run/a.sock"}: "",
		{Socket: "unix:///run/a.sock", ID: "spiffe://example.org/a"}: "",
		{ID: "spiffe://example.org/a"}:                               "needs identity.spiffe",
		{Socket: "/run/a.sock"}:                                      "want the socket",
		{Socket: "unix://run/a.sock"}:                                "want the socket",
		{Socket: "tcp://10.0.0.1:80"}:                                "want the socket",
		{Socket: "unix:///run/a.sock", ID: "https://example.org"}:    "identity.id",
	} {
		if err := s.Check(); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", s, err, want)
		}
	}
}
