package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// tag::test[]
// message is what ntfy gets.
type message struct {
	Topic, Title, Message, Click string
	Priority                     int
}

func TestNtfy(t *testing.T) {
	t.Setenv("NTFY_TOKEN", "tk_of_the_test")
	var (
		mu     sync.Mutex
		status = http.StatusOK
		last   message
	)
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tk_of_the_test" {
			t.Errorf("Authorization: %q", r.Header.Get("Authorization"))
		}
		last = message{}
		if err := json.NewDecoder(r.Body).Decode(&last); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
	}))
	settings := "server: " + ntfy.URL + "\ntopic: ops\ntoken: env:NTFY_TOKEN\n"

	sdktest.Channel(t, plugin(), "ntfy", settings, func(n sdk.Notice) {
		mu.Lock()
		defer mu.Unlock()
		if last.Topic != "ops" || last.Title != n.Subject || last.Message != n.Text || last.Click != n.URL {
			t.Errorf("%+v, want what is in %+v", last, n)
		}
	})
	for answer, kind := range map[int]string{403: "permission", 503: "unavailable", 429: "unavailable", 404: "invalid_argument", 302: "invalid_argument"} {
		mu.Lock()
		status = answer
		mu.Unlock()
		sdktest.ChannelFails(t, plugin(), "ntfy", settings, kind)
	}
	ntfy.Close()
	sdktest.ChannelFails(t, plugin(), "ntfy", settings, "unavailable")
}

// end::test[]
