//go:build lab

package lab

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// exchanges notes how the keys of each host were agreed on.
type exchanges struct{ sync.Map }

func (e *exchanges) Emit(_ string, typ event.Type, attrs map[string]any) error {
	if typ == event.HostConnect {
		e.Store(attrs["host"], []any{attrs["key_exchange"], attrs["host_key"], attrs["post_quantum"]})
	}
	return nil
}

// TestPostQuantum: a real sshd that has ML-KEM gets it, one that has not is
// reached with a classical exchange, or refused when a post-quantum one is
// required (.specs/sidera-post-quantum.md).
func TestPostQuantum(t *testing.T) {
	l := start(t)
	for _, require := range []bool{false, true} {
		ev := &exchanges{}
		p, err := remote.New(remote.Options{RunID: "kex", NoLease: true, AcceptNew: true, NoRecord: true, PostQuantum: require, Identities: []string{l.key}, KnownHosts: []string{l.known}, Events: ev})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		for family := range families {
			h := &fleet.Host{Name: family, Address: l.ip[family], Port: 22, User: "deploy"}
			_, err := p.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Script: "true"})
			got, _ := ev.Load(family)
			// OpenSSH 9.2; and one whose system-wide policy leaves ML-KEM out
			old := family == "debian" || family == "alma"
			switch {
			case require && old:
				if err == nil || got != nil || !strings.Contains(err.Error(), "no post-quantum key exchange") {
					t.Errorf("%s, required: %v, %v", family, got, err)
				}
			case err != nil || got == nil:
				t.Errorf("%s: %v, %v", family, got, err)
			default:
				t.Logf("%s: %v", family, got)
				if got := got.([]any); got[2] != !old || !old && got[0] != ssh.KeyExchangeMLKEM768X25519 {
					t.Errorf("%s: %v", family, got)
				}
			}
		}
	}

	// the newest OpenSSH also has keys that sign with ML-DSA, for the host and
	// for the login
	t.Run("keys", func(t *testing.T) {
		id := l.names["alpine"]
		key := filepath.Join(t.TempDir(), "id")
		docker(t, "exec", id, "sh", "-c", "ssh-keygen -q -t mldsa44-ed25519 -N '' -f /tmp/id && cat /tmp/id.pub >>/etc/ssh/lab_keys")
		if err := os.WriteFile(key, []byte(docker(t, "exec", id, "cat", "/tmp/id")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		host, _, _, _, err := ssh.ParseAuthorizedKey([]byte(docker(t, "exec", id, "cat", "/etc/ssh/ssh_host_mldsa44_ed25519_key.pub")))
		if err != nil {
			t.Fatal(err)
		}
		ev := &exchanges{}
		p, err := remote.New(remote.Options{RunID: "keys", NoLease: true, PostQuantum: true, Identities: []string{l.key}, KnownHosts: []string{l.known}, Events: ev,
			Secret: func(context.Context, secret.Ref) ([]byte, error) { return os.ReadFile(key) }})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		h := &fleet.Host{Name: "alpine", Address: l.ip["alpine"], Port: 22, User: "deploy", HostKeys: []ssh.PublicKey{host}, SSHKey: secret.Ref{Backend: "file", Location: "id"}}
		if _, err := p.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Script: "true"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := ev.Load("alpine"); got.([]any)[1] != ssh.KeyAlgoMLDSA44Ed25519 {
			t.Errorf("%v", got)
		}
	})
}
