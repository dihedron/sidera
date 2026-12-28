package syslog

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// listen is a syslog daemon of either kind.
func listen(t *testing.T, network, path string) (read func() string, stop func()) {
	t.Helper()
	b := make([]byte, 4096)
	if network == "unixgram" {
		c, err := net.ListenPacket(network, path)
		if err != nil {
			t.Fatal(err)
		}
		return func() string {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			n, _, err := c.ReadFrom(b)
			if err != nil {
				t.Fatal(err)
			}
			return string(b[:n])
		}, func() { _ = c.Close(); _ = os.Remove(path) }
	}
	l, err := net.Listen(network, path)
	if err != nil {
		t.Fatal(err)
	}
	return func() string {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		n, _ := c.Read(b)
		return string(b[:n])
	}, func() { _ = l.Close() }
}

func TestSink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no syslog")
	}
	path := filepath.Join(t.TempDir(), "log")
	if _, err := Dial(path); err == nil {
		t.Error("no socket, and no error")
	}
	for _, network := range []string{"unixgram", "unix"} {
		read, stop := listen(t, network, path)
		s, err := Dial(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Write(true, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if got := read(); !strings.HasPrefix(got, "<84>sidera-audit[") || !strings.HasSuffix(got, "]: {}\n") {
			t.Errorf("%s: %q", network, got)
		}
		_ = s.Close()
		_ = s.Close() // again
		stop()
	}
}

// The daemon is started again: the sink finds the new socket.
func TestRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no syslog")
	}
	path := filepath.Join(t.TempDir(), "log")
	_, stop := listen(t, "unixgram", path)
	s, err := Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if err := s.Write(false, []byte("lost")); err == nil {
		t.Error("nobody listens, and no error")
	}
	read, stop := listen(t, "unixgram", path)
	defer stop()
	if err := s.Write(false, []byte("found")); err != nil {
		t.Fatal(err)
	}
	if got := read(); !strings.HasPrefix(got, "<85>") {
		t.Errorf("%q", got)
	}
}

// A daemon that reads nothing costs one time-out, and then nothing for a
// while.
func TestStuck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no syslog")
	}
	path := filepath.Join(t.TempDir(), "log")
	_, stop := listen(t, "unixgram", path)
	defer stop()
	s, err := Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for err == nil && time.Since(start) < 20*time.Second {
		err = s.Write(false, make([]byte, 1024))
	}
	if err == nil {
		t.Skip("this kernel never fills up")
	}
	start = time.Now()
	for range 100 {
		if err := s.Write(false, []byte("x")); !errors.Is(err, ErrPaused) {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > writeTimeout {
		t.Errorf("the pause takes %v", d)
	}
}
