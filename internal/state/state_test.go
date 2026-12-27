package state

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/secret"
)

func TestResolve(t *testing.T) {
	key := bytes.Repeat([]byte{7}, dbos.KeySize)
	t.Setenv("T_KEY", base64.StdEncoding.EncodeToString(key)+"\n")
	t.Setenv("T_SHORT", "c2hvcnQ=")
	t.Setenv("T_PW", "pw")
	ref := func(name string) *secret.Ref {
		r, err := secret.Parse("env:" + name)
		if err != nil {
			t.Fatal(err)
		}
		return &r
	}
	full := config.State{URL: "postgres://a@db/x", Key: ref("T_KEY"), Password: ref("T_PW"), Migrate: true, Keep: time.Hour}
	got, err := Option{State: "postgres://b@db/y"}.Resolve(t.Context(), ".", &config.Config{State: full}, true)
	if err != nil || got.URL != "postgres://b@db/y" || got.Password != "pw" || !bytes.Equal(got.Key, key) || got.NoMigrate || got.Keep != time.Hour {
		t.Errorf("%+v, %v", got.URL, err)
	}
	for _, o := range []struct{ url, flag string }{{"", ""}, {"none", ""}, {"postgres://a@db/x", "none"}} {
		if _, err := (Option{State: o.flag}).Resolve(t.Context(), ".", &config.Config{State: config.State{URL: o.url}}, true); !errors.Is(err, ErrNone) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	for want, change := range map[string]func(*config.State){
		"state.key is not set":  func(s *config.State) { s.Key = nil },
		"state.key: want 32":    func(s *config.State) { s.Key = ref("T_SHORT") },
		"state.key: secret":     func(s *config.State) { s.Key = ref("T_NONE") },
		"state.password: secre": func(s *config.State) { s.Password = ref("T_NONE") },
	} {
		s := full
		change(&s)
		if _, err := (Option{}).Resolve(t.Context(), ".", &config.Config{State: s}, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	noKey := full
	noKey.Key = nil
	if _, err := (Option{}).Resolve(t.Context(), ".", &config.Config{State: noKey}, false); err != nil {
		t.Errorf("a command that needs no key: %v", err)
	}
}
