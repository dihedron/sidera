// Package dbostest gives the tests a PostgreSQL in a container.
package dbostest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const image = "postgres:17-alpine"

// Server is a PostgreSQL in a container, reached through its Unix socket: no
// port, no password, and none of the TLS that state.url wants of a network.
type Server struct{ ID, socket string }

var (
	once   sync.Once
	shared *Server
	failed string
)

// Shared starts the server that the tests of a package share; its TestMain
// calls Remove.
func Shared(t testing.TB) *Server {
	t.Helper()
	if testing.Short() {
		t.Skip("needs a PostgreSQL in a container")
	}
	if _, err := exec.LookPath("docker"); err != nil || runtime.GOOS != "linux" {
		t.Skip("needs docker, and a socket shared with its container")
	}
	once.Do(func() { shared, failed = Start() })
	if failed != "" {
		t.Fatal(failed)
	}
	return shared
}

// Start starts a server of its own; the text says what failed.
func Start() (*Server, string) {
	dir, err := os.MkdirTemp("", "sidera-pg")
	if err != nil {
		return nil, err.Error()
	}
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // the container's user makes the socket there
		return nil, err.Error()
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "--label", "sidera-test", "--network", "none", //nolint:gosec // a fixed command, for tests
		"-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-v", dir+":/var/run/postgresql", image, "-c", "fsync=off").Output()
	if err != nil {
		return nil, "docker run: " + err.Error()
	}
	s := &Server{ID: strings.TrimSpace(string(out)), socket: dir}
	if msg := s.wait(); msg != "" {
		s.Remove()
		return nil, msg
	}
	return s, ""
}

// wait returns once the server answers: the image restarts it once after it
// has made its database, so the process that answers must be the container's
// first.
func (s *Server) wait() string {
	for range 300 {
		if exec.Command("docker", "exec", s.ID, "sh", "-c", "[ \"$(cat /proc/1/comm)\" = postgres ] && pg_isready -qU postgres").Run() == nil { //nolint:gosec // the ID docker gave
			return ""
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "PostgreSQL does not answer"
}

// Remove removes the server.
func (s *Server) Remove() {
	_ = exec.Command("docker", "rm", "-f", s.ID).Run() //nolint:gosec // the ID docker gave
	// the image makes the directory its own
	_ = exec.Command("docker", "run", "--rm", "--network", "none", "-v", s.socket+":/d", "--entrypoint", "chown", image, //nolint:gosec // a fixed command, for tests
		"-R", strconv.Itoa(os.Getuid()), "/d").Run()
	_ = os.RemoveAll(s.socket)
}

// URL is its state.url.
func (s *Server) URL() string {
	return "postgres://postgres@/postgres?host=" + filepath.ToSlash(s.socket)
}

// SQL runs a query and returns its answer.
func (s *Server) SQL(t testing.TB, query string) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", s.ID, "psql", "-U", "postgres", "-Atc", query).CombinedOutput() //nolint:gosec // for tests
	if err != nil {
		t.Fatalf("%s: %v\n%s", query, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Remove removes the server of Shared, if there is one.
func Remove() {
	if shared != nil {
		shared.Remove()
	}
}

// Refuses runs a statement as a user in a database, and gives the error.
func (s *Server) Refuses(t testing.TB, user, database, query string) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", s.ID, "psql", "-U", user, "-d", database, "-Atc", query).CombinedOutput() //nolint:gosec // for tests
	if err == nil {
		t.Errorf("%s as %s: it is not refused", query, user)
	}
	return string(out)
}
