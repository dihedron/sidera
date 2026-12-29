//go:build unix

package remote

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCutShort ends the scripts that write a file as sshd does for a call that
// is cancelled: TERM for the whole group of processes, and then the end of the
// input. Nothing of theirs is left, and the old file is as it was.
func TestCutShort(t *testing.T) {
	std := func(name string) string {
		text, err := os.ReadFile(filepath.Join("..", "std", "sh", name+".sh"))
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	// it sends a part of the file, and then nothing
	stuck := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write([]byte("new"))
		w.(http.Flusher).Flush()
		select {
		case <-stuck:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(stuck) })
	sum := strings.Repeat("0", 64)

	for shell, sh := range shells(t) {
		for name, tc := range map[string]struct {
			text string
			args func(dir string) []string
		}{
			"file_write":    {std("file_write"), func(dir string) []string { return []string{dir + "/f", "600", "", sum, ""} }},
			"file_download": {std("file_download"), func(dir string) []string { return []string{server.URL, dir + "/f", "600", "", sum} }},
			"put":           {script("put"), func(dir string) []string { return []string{dir + "/f", "600", "", sum} }},
			// the archive is the copy that sidera made, and goes with the rest
			"file_unpack": {std("file_unpack"), func(dir string) []string { return []string{dir + "/.sr.archive", dir, "tar", "0"} }},
		} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "f"), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				waits := func() bool {
					made, _ := filepath.Glob(filepath.Join(dir, ".sr.*"))
					return len(made) > 0
				}
				if name == "file_unpack" {
					// a pipe that nobody writes to: the script waits for it
					pipe := filepath.Join(dir, ".sr.archive")
					if err := syscall.Mkfifo(pipe, 0o600); err != nil {
						t.Fatal(err)
					}
					waits = func() bool {
						// Refused until somebody reads; then open until the end of the
						// test. Earlier, the signal may find the script without its trap,
						// or a subshell that is about to forget the trap that it caught,
						// and then waits for ever: only here, as an archive has an end.
						w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
						if err == nil {
							t.Cleanup(func() { _ = w.Close() })
						}
						return err == nil
					}
				}
				terminate(t, request{text: tc.text, args: tc.args(dir), shell: sh, stdin: true}, waits)
				left, err := os.ReadDir(dir)
				if err != nil || len(left) != 1 {
					t.Errorf("left: %v, %v", left, err)
				}
				if got, err := os.ReadFile(filepath.Join(dir, "f")); err != nil || string(got) != "old" {
					t.Errorf("the file is %q, %v", got, err)
				}
			})
		}
	}
}

// terminate starts a script, with a part of its input, waits until waits says
// that it has something to leave behind, and ends it.
func terminate(t *testing.T, r request, waits func() bool) {
	t.Helper()
	a, err := assemble(r)
	if err != nil {
		t.Fatal(err)
	}
	in, input := io.Pipe()
	var said bytes.Buffer
	c := exec.CommandContext(t.Context(), "sh", "-c", a.command)
	c.Stdin, c.Stdout, c.Stderr = in, &said, &said
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = input.Write(append(a.input, "new"...)) }()
	for start := time.Now(); !waits(); time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Errorf("it does not get to work: %s", &said)
			break
		}
	}
	time.Sleep(200 * time.Millisecond) // until it waits
	if err := syscall.Kill(-c.Process.Pid, syscall.SIGTERM); err != nil {
		t.Error(err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = input.Close()
	if err := c.Wait(); err == nil {
		t.Error("it ended well")
	}
}
