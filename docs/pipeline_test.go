package docs

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The script of the pipelines asks again after a failure of the server, with
// the same key, waits until the run is over, and fails if the run did.
func TestPipelineScript(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	for _, c := range []struct {
		state, params, body string
		ok                  bool
	}{
		{"succeeded", `{"version": "1.4.2"}`, `{"mode": "apply", "params": {"version": "1.4.2"}}`, true},
		{"failed", "", `{"mode": "apply", "params": {}}`, false},
		{"interrupted", "", `{"mode": "apply", "params": {}}`, false},
	} {
		t.Run(c.state, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked, looks []string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				state := "running"
				switch {
				case r.Header.Get("Authorization") != "Bearer sesame":
					w.WriteHeader(http.StatusUnauthorized)
					return
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/voyages/12/runs":
					body, _ := io.ReadAll(r.Body)
					asked = append(asked, r.Header.Get("Idempotency-Key")+" "+string(body))
					if len(asked) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				case r.Method == http.MethodGet && r.URL.String() == "/api/v1/runs/7?wait=50":
					looks = append(looks, "")
					if len(looks) == 2 {
						panic(http.ErrAbortHandler) // the connection breaks
					}
					if len(looks) > 2 {
						state = c.state
					}
				default:
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprintf(w, `{"id": 7, "state": %q, "changes": 2, "message": "a\nb", "url": "https://sidera.example.org/runs/7"}`, state)
			}))
			defer s.Close()
			args := []string{"example/pipeline/voyage.sh", "12"}
			if c.params != "" {
				args = append(args, c.params)
			}
			cmd := exec.CommandContext(t.Context(), "sh", args...)
			cmd.Env = append(cmd.Environ(), "SIDERA_URL="+s.URL, "SIDERA_TOKEN=sesame", "SIDERA_KEY=job 1")
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.ok || !strings.Contains(string(out), "https://sidera.example.org/runs/7") || !strings.Contains(string(out), c.state+", 2 changes") {
				t.Errorf("%v\n%s", err, out)
			}
			if want := "job 1 " + c.body; !slices.Equal(asked, []string{want, want}) || len(looks) != 3 {
				t.Errorf("asked %q, looked %d times", asked, len(looks))
			}
		})
	}
}

// The pipelines are YAML, and run the script.
func TestPipelines(t *testing.T) {
	for _, name := range []string{"github.yml", "gitlab.yml"} {
		text := read(t, "example/pipeline/"+name)
		var v map[string]any
		if err := yaml.Unmarshal([]byte(text), &v); err != nil || !strings.Contains(text, "./voyage.sh 12") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every file that the manual includes is there: aldvs writes the directive
// into the PDF where it is not, and goes on.
func TestIncludes(t *testing.T) {
	files, err := filepath.Glob("manual/*.adoc")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range append(files, "manual.adoc") {
		for _, m := range regexp.MustCompile(`(?m)^include::([^\[]+)\[`).FindAllStringSubmatch(read(t, f), -1) {
			if _, err := os.Stat(filepath.Join(filepath.Dir(f), m[1])); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
}
