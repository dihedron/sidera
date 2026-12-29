package serve

import (
	_ "embed"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

//go:embed testdata/sign_in.yaml
var signInYAML string

func TestSignInSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the defaults of production mode are paths of Unix")
	}
	t.Setenv("SERVE_KEY", "nonsense") // the web role does not read it
	t.Setenv("SERVE_PW", "pw")
	t.Setenv("SERVE_LDAP", "hunter2")
	with := func(role string, change ...string) (*settings, error) {
		text := strings.NewReplacer(change...).Replace(signInYAML)
		return load(t.Context(), conf(t, map[string]string{"sign_in": text}), role)
	}
	set, err := with("web")
	if err != nil {
		t.Fatal(err)
	}
	if set.noLocal || set.emergency != "breakglass" || len(set.providers) != 2 || set.providers[0].Name() != "corp" || set.providers[0].Title() != "Example account" ||
		!slices.Equal(set.providers[0].Allow(), []string{"sidera-users"}) || set.providers[1].Name() != "sso" || set.providers[1].Title() != "sso" {
		t.Errorf("%+v", set)
	}
	if set, err = with("web", "local: emergency", "local: no", "emergency_user: breakglass", "", "      title: Example account\n", ""); err != nil || !set.noLocal || set.emergency != "" || set.providers[0].Title() != "corp" {
		t.Errorf("%+v, %v", set, err)
	}
	if set, err := load(t.Context(), conf(t, nil), "web"); err != nil || set.noLocal || set.emergency != "" || set.providers != nil {
		t.Errorf("without the section: %+v, %v", set, err)
	}
	for want, change := range map[string][]string{
		"goes with local: emergency": {"local: emergency", "local: yes"},
		"needs emergency_user":       {"emergency_user: breakglass", ""},
		"emergency_user: the name":   {"breakglass", "Break Glass"},
		`local "maybe"`:              {"local: emergency", "local: maybe"},
		"without a provider":         {signInYAML[strings.Index(signInYAML, "  providers:"):], ""},
		`name "program"`:             {"name: corp", "name: program"},
		`name "local"`:               {"name: corp", "name: local"},
		`name "Corp"`:                {"name: corp", "name: Corp"},
		"allow: want the groups":     {"[sidera-users]", "[]"},
		"allow: want":                {"[sidera-users]", `[" "]`},
		"bind_password: want a":      {"bind_password: env:SERVE_LDAP", "bind_password: hunter2"},
		"bind_password: secret":      {"env:SERVE_LDAP", "env:SERVE_NONE"},
		"passwords go over it":       {"ldaps://", "ldap://"},
		"ca: open":                   {"bind_dn", "ca: " + filepath.Join(t.TempDir(), "none") + "\n        bind_dn"},
		"client_secret: want a":      {"client_secret: env:SERVE_LDAP", "client_secret: hunter2"},
		`issuer "http://`:            {"issuer: https", "issuer: http"},
		"(sso): ca: open":            {"client_id", "ca: none.pem\n        client_id"},
		"field insecure not found":   {"bind_dn", "insecure: true\n        bind_dn"},
	} {
		_, err := with("web", change...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %s", change, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the value is in the error: %v", err)
		}
	}
	text := signInYAML + signInYAML[strings.Index(signInYAML, "    - name: sso"):]
	if _, err := load(t.Context(), conf(t, map[string]string{"sign_in": text}), "web"); err == nil || !strings.Contains(err.Error(), "no name twice") {
		t.Errorf("the same provider twice: %v", err)
	}
	i := strings.Index(signInYAML, "      oidc:")
	oidc, allow := signInYAML[i:strings.LastIndex(signInYAML, "      allow")], "      allow: [sidera-users]\n"
	for what, change := range map[string][2]string{"no kind": {oidc, ""}, "both kinds": {allow, oidc + allow}} {
		if _, err := with("web", change[0], change[1]); err == nil || !strings.Contains(err.Error(), "want either ldap or oidc") {
			t.Errorf("a provider of %s: %v", what, err)
		}
	}
}
