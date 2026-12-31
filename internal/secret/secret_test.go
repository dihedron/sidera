package secret

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]Ref{
		"env:DB_PASSWORD":                  {"env", "DB_PASSWORD"},
		"file:keys/db.pass":                {"file", "keys/db.pass"},
		"vault:kv/db#password":             {"vault", "kv/db#password"},
		"sops:secrets.yaml#db.pass":        {"sops", "secrets.yaml#db.pass"},
		"vault:kv/a:b":                     {"vault", "kv/a:b"},
		"toy2:x":                           {"toy2", "x"},
		"identity:https://bao.example.org": {"identity", "https://bao.example.org"},
	} {
		r, err := Parse(in)
		if err != nil || r != want || r.String() != in {
			t.Fatalf("Parse(%q) = %+v, %v", in, r, err)
		}
	}
	for in, want := range map[string]string{
		"":                                      "want backend:location",
		"env":                                   "want backend:location",
		"env:":                                  "want backend:location",
		"env:1X":                                "invalid environment variable name",
		"file:a\x00b":                           "invalid path",
		"Aws:x":                                 "invalid backend",
		"a-b:x":                                 "invalid backend",
		"abcdefghijklmnopq:x":                   "invalid backend",
		"vault:a\nb":                            "invalid location",
		"identity:a b":                          "invalid audience",
		"identity:" + strings.Repeat("x", 1025): "invalid audience",
		"vault:a\x00b":                          "invalid location",
		"vault:" + strings.Repeat("x", 1025):    "location longer than 1024 bytes",
	} {
		if _, err := Parse(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Parse(%q) err = %v, want %q", in, err, want)
		}
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pass"), []byte("s3cr3t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, MaxSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	res := Resolver{Root: dir, LookUp: func(n string) (string, bool) { return "v-" + n, n == "SET" }}
	ctx := context.Background()
	for ref, want := range map[string]string{
		"env:SET":                            "v-SET",
		"file:pass":                          "s3cr3t",
		"file:" + filepath.Join(dir, "pass"): "s3cr3t",
	} {
		r, _ := Parse(ref)
		v, err := res.Resolve(ctx, r)
		if err != nil || string(v) != want {
			t.Fatalf("Resolve(%s) = %q, %v", ref, v, err)
		}
	}
	for ref, want := range map[string]string{
		"env:UNSET": "not set",
		"file:big":  "larger than",
	} {
		r, _ := Parse(ref)
		if _, err := res.Resolve(ctx, r); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Resolve(%s) err = %v, want %q", ref, err, want)
		}
	}
	for _, ref := range []string{"file:missing", "file:."} {
		r, _ := Parse(ref)
		if _, err := res.Resolve(ctx, r); err == nil || !strings.HasPrefix(err.Error(), "secret "+ref+": ") {
			t.Fatalf("Resolve(%s) err = %v", ref, err)
		}
	}
	r, _ := Parse("vault:kv/x")
	if _, err := res.Resolve(ctx, r); !errors.Is(err, ErrPlugin) {
		t.Fatalf("vault: %v", err)
	}
	t.Setenv("SR_SECRET_TEST", "x")
	r, _ = Parse("env:SR_SECRET_TEST")
	if v, err := (Resolver{}).Resolve(ctx, r); err != nil || string(v) != "x" {
		t.Fatalf("os env: %q, %v", v, err)
	}
}

// source is a plugin backend for the tests: it counts its calls.
type source struct {
	mu    sync.Mutex
	calls map[string]int
	gate  chan struct{} // when set, Resolve waits for it
	fail  error
	value []byte
}

func (s *source) resolve(_ context.Context, r Ref) ([]byte, string, error) {
	if s.gate != nil {
		<-s.gate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[r.String()]++
	if s.fail != nil {
		return nil, "", s.fail
	}
	if s.value != nil {
		return s.value, "", nil
	}
	return []byte("v-" + r.Location), "l-" + r.Location, nil
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	src := &source{}
	var protected []string
	run := &Run{
		Builtin: Resolver{LookUp: func(n string) (string, bool) { return "e-" + n, true }},
		Source:  src.resolve,
		Protect: func(s string) { protected = append(protected, s) },
	}
	for _, ref := range []string{"toy:a", "toy:a", "toy:b", "env:X", "env:X"} {
		r, _ := Parse(ref)
		v, err := run.Resolve(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"toy": "v-" + r.Location, "env": "e-" + r.Location}[r.Backend]; string(v) != want {
			t.Fatalf("%s = %q, want %q", ref, v, want)
		}
	}
	if src.calls["toy:a"] != 1 || src.calls["toy:b"] != 1 {
		t.Fatalf("calls %v: the run resolves each reference once", src.calls)
	}
	if strings.Join(protected, ",") != "v-a,v-b,e-X" {
		t.Fatalf("protected %q", protected)
	}
	if l := run.Leases(); len(l) != 1 || strings.Join(l["toy"], ",") != "l-a,l-b" {
		t.Fatalf("leases %v", l)
	}
	// a failure is not cached, and names the reference, not a value
	src.fail = errors.New("permission: denied")
	r, _ := Parse("toy:c")
	if _, err := run.Resolve(ctx, r); err == nil || err.Error() != "secret toy:c: permission: denied" {
		t.Fatalf("err = %v", err)
	}
	src.fail = nil
	if _, err := run.Resolve(ctx, r); err != nil || src.calls["toy:c"] != 2 {
		t.Fatalf("retry: %v, %v", err, src.calls)
	}
	// the size cap holds for every backend
	src.value = make([]byte, MaxSize+1)
	r, _ = Parse("toy:big")
	if _, err := run.Resolve(ctx, r); err == nil || !strings.Contains(err.Error(), "larger than 65536 bytes") {
		t.Fatalf("big: %v", err)
	}
	// no source yet: the plugins are not open
	r, _ = Parse("vault:x")
	if _, err := (&Run{}).Resolve(ctx, r); !errors.Is(err, ErrPlugin) {
		t.Fatalf("no source: %v", err)
	}
}

// Settings of plugins take the built-in backends only: no source depends on
// another, or on itself.
func TestRunSettings(t *testing.T) {
	run := &Run{Builtin: Resolver{LookUp: func(string) (string, bool) { return "x", true }}, Source: (&source{}).resolve}
	r, _ := Parse("env:T")
	if v, err := run.Settings(context.Background(), r); err != nil || string(v) != "x" {
		t.Fatalf("env: %q, %v", v, err)
	}
	r, _ = Parse("vault:kv/t#token")
	if _, err := run.Settings(context.Background(), r); err == nil || err.Error() != "secret vault:kv/t#token: a plugin's settings take env:, file: and identity: secrets only" {
		t.Fatalf("vault: %v", err)
	}
}

// A token ends before the run may: each use asks for a new one, which is masked
// as every secret, and a plugin's settings may have it.
func TestIdentity(t *testing.T) {
	n := 0
	var protected []string
	run := &Run{Protect: func(s string) { protected = append(protected, s) }}
	r, _ := Parse("identity:openbao")
	if _, err := run.Settings(t.Context(), r); err == nil || !strings.Contains(err.Error(), "set identity.spiffe") {
		t.Fatalf("nobody vouches: %v", err)
	}
	run.Builtin.Token = func(_ context.Context, audience string) ([]byte, error) {
		if n++; n == 3 {
			return nil, errors.New("no entry")
		}
		return fmt.Appendf(nil, "%s-%d", audience, n), nil
	}
	for _, want := range []string{"openbao-1", "openbao-2"} {
		if v, err := run.Settings(t.Context(), r); err != nil || string(v) != want {
			t.Fatalf("%q, %v, want %s", v, err, want)
		}
	}
	if strings.Join(protected, ",") != "openbao-1,openbao-2" {
		t.Fatalf("protected %q", protected)
	}
	if _, err := run.Resolve(t.Context(), r); err == nil || err.Error() != "secret identity:openbao: no entry" {
		t.Fatalf("%v", err)
	}
	if err := CheckBackend(Identity); err == nil {
		t.Error("a plugin may serve identity")
	}
}

// Concurrent tasks asking for one reference share one call.
func TestRunSingleFlight(t *testing.T) {
	src := &source{gate: make(chan struct{})}
	run := &Run{Source: src.resolve}
	r, _ := Parse("toy:a")
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for range 100 {
		wg.Go(func() {
			v, err := run.Resolve(context.Background(), r)
			if err == nil && string(v) != "v-a" {
				err = errors.New("wrong value " + string(v))
			}
			errs <- err
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(src.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if src.calls["toy:a"] != 1 {
		t.Fatalf("calls %v", src.calls)
	}
	// a caller whose context ends stops waiting
	src2 := &source{gate: make(chan struct{})}
	run2 := &Run{Source: src2.resolve}
	go func() { _, _ = run2.Resolve(context.Background(), r) }()
	time.Sleep(10 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run2.Resolve(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	close(src2.gate)
}

func TestPrefixes(t *testing.T) {
	for _, bad := range []string{"", "kv/hosts", "Vault:x", "vault:kv/../x", "vault:kv/%2e%2e/", `file:a\b`} {
		if ParsePrefix(bad) == nil {
			t.Errorf("%q is a prefix", bad)
		}
	}
	p := Prefixes{"vault:kv/hosts/", "vault:kv/web", "env:HOST_", "sops:hosts.yaml#", "file:keys"}
	for _, s := range p {
		if err := ParsePrefix(s); err != nil {
			t.Error(err)
		}
	}
	for ref, want := range map[string]bool{
		"vault:kv/hosts/a#pw": true, "vault:kv/hosts/a/b#pw": true, "vault:kv/web": true, "vault:kv/web#pw": true, "vault:kv/web/a": true,
		"env:HOST_A": true, "sops:hosts.yaml#a.b": true, "file:keys/a..b": true,
		"vault:kv/hosts": false, "vault:kv/website#pw": false, "vault:kv/hosts/../a#pw": false, "vault:kv/hosts/a#../b": false,
		"vault:kv/hosts/%2e%2e/a": false, "env:HOME": false, "sops:hosts.yaml": false, "file:keys/..": false, `file:keys/..\x`: false, "file:key": false,
	} {
		r, err := Parse(ref)
		if err != nil {
			t.Fatal(err)
		}
		if p.Allow(r) != want {
			t.Errorf("%s: %v, want %v", ref, !want, want)
		}
	}
	if (Prefixes)(nil).Allow(Ref{Backend: "env", Location: "A"}) {
		t.Error("nothing listed allows something")
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"env:A", "file:a/b", "vault:kv/db#pw", "x:", ":", "toy:\n", "a:b:c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := Parse(s)
		if err != nil {
			return
		}
		if r.String() != s {
			t.Fatalf("%q parsed as %q", s, r)
		}
		if !Builtin(r.Backend) && (len(r.Location) > maxLocation || strings.ContainsAny(r.Location, "\x00\n")) {
			t.Fatalf("%q: bad location accepted", s)
		}
		if again, err := Parse(r.String()); err != nil || again != r {
			t.Fatalf("%q: not stable: %v", s, err)
		}
	})
}
