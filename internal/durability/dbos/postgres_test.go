package dbos

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const image = "postgres:17-alpine"

// server is a PostgreSQL in a container, reached through its Unix socket: no
// port, no password, and none of the TLS that state.url wants of a network.
type server struct{ id, socket string }

var (
	once   sync.Once
	shared *server
	failed string
)

// postgres starts the server the tests share; TestMain removes it.
func postgres(t testing.TB) *server {
	t.Helper()
	if testing.Short() {
		t.Skip("needs a PostgreSQL in a container")
	}
	if _, err := exec.LookPath("docker"); err != nil || runtime.GOOS != "linux" {
		t.Skip("needs docker, and a socket shared with its container")
	}
	once.Do(func() { shared, failed = startServer() })
	if failed != "" {
		t.Fatal(failed)
	}
	return shared
}

func startServer() (*server, string) {
	dir, err := os.MkdirTemp("", "sidera-pg")
	if err != nil {
		return nil, err.Error()
	}
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // the container's user makes the socket there
		return nil, err.Error()
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "--label", "sidera-test", "--network", "none",
		"-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-v", dir+":/var/run/postgresql", image, "-c", "fsync=off").Output()
	if err != nil {
		return nil, "docker run: " + err.Error()
	}
	s := &server{id: strings.TrimSpace(string(out)), socket: dir}
	if msg := s.wait(); msg != "" {
		s.remove()
		return nil, msg
	}
	return s, ""
}

// wait returns once the server answers: the image restarts it once after it
// has made its database, so the process that answers must be the container's
// first.
func (s *server) wait() string {
	for range 300 {
		if exec.Command("docker", "exec", s.id, "sh", "-c", "[ \"$(cat /proc/1/comm)\" = postgres ] && pg_isready -qU postgres").Run() == nil {
			return ""
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "PostgreSQL does not answer"
}

func (s *server) remove() {
	_ = exec.Command("docker", "rm", "-f", s.id).Run()
	_ = os.RemoveAll(s.socket)
}

func (s *server) url() string {
	return "postgres://postgres@/postgres?host=" + filepath.ToSlash(s.socket)
}

func (s *server) sql(t *testing.T, query string) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", s.id, "psql", "-U", "postgres", "-Atc", query).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", query, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestMain(m *testing.M) {
	if os.Getenv(crashEnv) != "" {
		os.Exit(crashMain())
	}
	code := m.Run()
	if shared != nil {
		shared.remove()
	}
	os.Exit(code)
}
