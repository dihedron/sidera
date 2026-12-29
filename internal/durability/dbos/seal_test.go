package dbos

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func FuzzOpen(f *testing.F) {
	s, err := newSealer(testKey)
	if err != nil {
		f.Fatal(err)
	}
	at := place{Run: "r", Task: "main", Position: 1, Kind: "step", Name: "a.b@h"}
	f.Add(s.seal(at, []byte("x")))
	f.Add("")
	f.Add("AAAA")
	moved := at
	moved.Position++
	f.Fuzz(func(t *testing.T, sealed string) {
		if _, err := s.open(moved, sealed); err == nil {
			t.Fatalf("%q opens in another place", sealed)
		}
	})
}

func TestSealEveryByte(t *testing.T) {
	s, err := newSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	at := place{Run: "r", Task: "main", Kind: "step", Name: "a.b"}
	sealed := s.seal(at, []byte("result"))
	if got, err := s.open(at, sealed); err != nil || string(got) != "result" {
		t.Fatalf("open = %q, %v", got, err)
	}
	rawBytes, _ := base64.StdEncoding.DecodeString(sealed)
	for i := range rawBytes {
		b := bytes.Clone(rawBytes)
		b[i] ^= 1
		if _, err := s.open(at, base64.StdEncoding.EncodeToString(b)); err == nil {
			t.Fatalf("byte %d changed, and it opens", i)
		}
	}
	for _, p := range []place{{Run: "q", Task: "main", Kind: "step", Name: "a.b"}, {Run: "r", Task: "main/x", Kind: "step", Name: "a.b"}, {Run: "r", Task: "main", Position: 1, Kind: "step", Name: "a.b"}, {Run: "r", Task: "main", Kind: "end", Name: "a.b"}, {Run: "r", Task: "main", Kind: "step", Name: "a.c"}} {
		if _, err := s.open(p, sealed); err == nil {
			t.Fatalf("it opens at %+v", p)
		}
	}
	if _, err := newSealer([]byte("short")); err == nil {
		t.Fatal("a short key was accepted")
	}
}

func TestPoolConfig(t *testing.T) {
	const pw = "p" + "w"
	for url, want := range map[string]string{
		"postgres://u@db/s?sslmode=verify-full":   "",
		"postgres:///s?host=/run/postgresql":      "",
		"postgres://u:" + pw + "@db/s":            "holds a password",
		"postgres://u@db/s?password=" + pw:        "holds a password",
		"postgres://u@db/s":                       "want sslmode=verify-full",
		"postgres://u@db/s?sslmode=disable":       "want sslmode=verify-full",
		"postgres://u@db/s?sslmode=require":       "want sslmode=verify-full",
		"postgres://u@db/s?sslmode=verify-ca":     "want sslmode=verify-full",
		"host=db user=u sslmode=verify-full":      "want postgres://",
		"mysql://db/s":                            "want postgres://",
		"postgres://u@db/s?sslmode=nonsense":      "want postgres://",
		"postgres://u@db:x/s?sslmode=verify-full": "want postgres://",
	} {
		c, err := PoolConfig(url, "given")
		if want == "" {
			if err != nil || c.ConnConfig.Password != "given" {
				t.Errorf("%s: %v", url, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), pw) {
			t.Errorf("%s: err = %v, want %q", url, err, want)
		}
	}
}

// A server that waits two hours for a controller whose machine is gone keeps
// its locks as long, and nobody can go on with its runs.
func TestPoolConfigKeepalives(t *testing.T) {
	c, err := PoolConfig("postgres:///s?host=/run/postgresql&tcp_keepalives_idle=90", "")
	if err != nil {
		t.Fatal(err)
	}
	got := c.ConnConfig.RuntimeParams
	for name, want := range map[string]string{"tcp_keepalives_idle": "90", "tcp_keepalives_interval": "10", "tcp_keepalives_count": "3", "tcp_user_timeout": "60000"} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
}

func TestIgnoreEnv(t *testing.T) {
	t.Setenv("DBOS__APPVERSION", "x")
	t.Setenv("DBOS_DOMAIN", "x")
	ignoreEnv()
	for _, n := range []string{"DBOS__APPVERSION", "DBOS_DOMAIN"} {
		if v, ok := os.LookupEnv(n); ok {
			t.Errorf("%s = %q is still set", n, v)
		}
	}
}

// The connection to PostgreSQL has a post-quantum key exchange: it is the
// first that is offered. The server here is one up to the handshake only.
func TestPoolConfigPostQuantum(t *testing.T) {
	c, err := PoolConfig("postgres://u@localhost/s?sslmode=verify-full", "")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	offered := make(chan []tls.CurveID, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := io.ReadFull(conn, make([]byte, 8)); err != nil { // SSLRequest
			return
		}
		_, _ = conn.Write([]byte("S"))
		_ = tls.Server(conn, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { //nolint:gosec // it never gets to a version
			offered <- h.SupportedCurves
			return nil, io.EOF
		}}).HandshakeContext(context.Background())
	}()
	cc := c.ConnConfig
	cc.Port = uint16(l.Addr().(*net.TCPAddr).Port) //nolint:gosec // a port
	cc.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if conn, err := pgx.ConnectConfig(ctx, cc); err == nil {
		_ = conn.Close(ctx)
		t.Fatal("connected to nothing")
	}
	select {
	case got := <-offered:
		if len(got) == 0 || got[0] != tls.X25519MLKEM768 {
			t.Errorf("offered %v", got)
		}
	case <-ctx.Done():
		t.Error("no handshake")
	}
}
