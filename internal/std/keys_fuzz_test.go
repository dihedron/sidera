package std

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzPublicKey gives what a host may answer to the parser of public keys.
func FuzzPublicKey(f *testing.F) {
	f.Add("")
	f.Add("-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAGb9ECWmEzf6FQbrBZ9w7lshQhqowtrbLDFw4rXAxZuE=\n-----END PUBLIC KEY-----\n")
	f.Add("-----BEGIN PUBLIC KEY-----\naHVzaA==\n-----END PUBLIC KEY-----\n")
	f.Fuzz(func(t *testing.T, text string) {
		if key, err := publicKey(text); (key == nil) == (err == nil) {
			t.Fatalf("%v, %v", key, err)
		}
	})
}

// FuzzKeptFiles gives the operations files that they did not write: they may
// refuse them, and never replace them.
func FuzzKeptFiles(f *testing.F) {
	f.Add([]byte("hush"), []byte("x"))
	f.Add([]byte("-----BEGIN PRIVATE KEY-----\naHVzaA==\n-----END PRIVATE KEY-----\n"), []byte("-----BEGIN CERTIFICATE-----\naHVzaA==\n-----END CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, key, crt []byte) {
		e := Env{Root: t.TempDir()}
		for name, b := range map[string][]byte{"k": key, "ca.key": key, "ca.crt": crt} {
			if err := os.WriteFile(filepath.Join(e.Root, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = e.sshKey(sshKeyIn{Dest: "k"}, true)
		_, _ = e.password(passwordIn{Dest: "k", Length: 32}, true)
		_, _ = e.keepCA(caIn{Dest: "ca", Name: "x", Days: 1}, true)
		for _, name := range []string{"k", "ca.key"} {
			if got, err := os.ReadFile(filepath.Join(e.Root, name)); err != nil || string(got) != string(key) {
				t.Fatalf("%s was replaced: %q, %v", name, got, err)
			}
		}
	})
}
