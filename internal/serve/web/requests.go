package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

// exchange is a request that an operation made to a service, with its answer, as
// a page shows it.
type exchange struct {
	Title, Took string
	Request     string // as a command, or as the text of the plugin
	Partly      bool   // the command lacks something of the request
	Result      string
	Error       string
	Headers     [][2]string // of the answer
	Response    string
	Again       int // how often it was asked again, with the same answer
}

// body is what the events have of one: a text only if its secrets could be found.
type body struct {
	Type string  `json:"content_type"`
	Size int64   `json:"size"`
	Text *string `json:"text"`
}

// asked is the event of a request.
type asked struct {
	Type, Title, Result, Error string
	Took                       int64 `json:"duration_ms"`
	SignIn                     bool  `json:"sign_in"`
	Repeated                   int
	Text                       struct{ Request, Response string }
	HTTP                       struct {
		Method, URL string
		Request     *body
		Response    *body
		Sent        [][2]string `json:"request_headers"`
		Got         [][2]string `json:"response_headers"`
	}
	GRPC struct {
		Target, Method string
		Requests       []body
		Asked          int64 `json:"request_count"`
		Responses      []body
		Answered       int64       `json:"response_count"`
		Details        []body      `json:"status_details"`
		Sent           [][2]string `json:"request_metadata"`
		Got            [][2]string `json:"response_metadata"`
	}
}

// requests shows what an operation asked services for, and responses what they
// answered. The path is as that of commands.
func (s *server) requests(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.exchanges(w, r, by, "requests")
}

func (s *server) responses(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.exchanges(w, r, by, "responses")
}

func (s *server) exchanges(w http.ResponseWriter, r *http.Request, by *asker, part string) error {
	events, err := s.eventsOf(r, by)
	if err != nil {
		return err
	}
	list, err := exchangesOf(events)
	if err == nil {
		s.render(w, r, http.StatusOK, "run", part, list)
	}
	return err
}

// exchangesOf makes the entries of the page from the request events of an
// operation.
func exchangesOf(events []store.Event) (list []exchange, err error) {
	for _, raw := range events {
		var e struct {
			Type  engine.EventType `json:"type"`
			Attrs json.RawMessage  `json:"attrs"`
		}
		var a asked
		err := json.Unmarshal(raw.Event, &e)
		if err == nil && e.Type == engine.Request {
			err = json.Unmarshal(e.Attrs, &a)
		}
		if err != nil {
			return nil, fmt.Errorf("the event %d.%d: %w", raw.Part, raw.Seq, err)
		}
		switch {
		case e.Type != engine.Request:
			continue
		case a.Repeated > 0 && len(list) > 0:
			list[len(list)-1].Again = a.Repeated
			continue
		}
		x := exchange{Title: a.Title, Result: a.Result, Error: a.Error, Took: (time.Duration(a.Took) * time.Millisecond).String()}
		switch a.Type {
		case "http":
			x.Request, x.Partly = curl(a)
			x.Headers, x.Response = a.HTTP.Got, a.HTTP.Response.show(a.SignIn)
		case "grpc":
			x.Request, x.Partly = grpcurl(a)
			x.Headers, x.Response = a.GRPC.Got, several(a.GRPC.Responses, a.GRPC.Answered, a.SignIn)
			if len(a.GRPC.Details) > 0 {
				x.Response = strings.TrimSpace(x.Response + "\n" + several(a.GRPC.Details, 0, false))
			}
		default: // a type of a newer version has neither
			x.Request, x.Response = a.Text.Request, a.Text.Response
		}
		list = append(list, x)
	}
	return list, nil
}

// show is a body for a person; JSON over several lines.
func (b *body) show(signIn bool) string {
	switch {
	case signIn:
		return "(a request to sign in: its bodies are not recorded)"
	case b == nil:
		return ""
	case b.Text == nil:
		return fmt.Sprintf("(%s, %d bytes: not shown, as its secrets cannot be told)", b.kind(), b.Size)
	}
	var out bytes.Buffer
	if json.Indent(&out, []byte(*b.Text), "", "  ") == nil {
		return out.String()
	}
	return *b.Text
}

func (b *body) kind() string {
	if b.Type == "" {
		return "of no type"
	}
	return b.Type
}

// several are the messages of a stream, of which there were count.
func several(list []body, count int64, signIn bool) string {
	if signIn {
		return (*body)(nil).show(true)
	}
	var out []string
	for i := range list {
		out = append(out, list[i].show(false))
	}
	if more := count - int64(len(list)); more > 0 {
		out = append(out, fmt.Sprintf("(and %d more)", more))
	}
	return strings.Join(out, "\n")
}

// whole says whether a text has all of what was sent: neither masked nor cut.
func whole(texts ...string) bool {
	for _, t := range texts {
		if strings.Contains(t, redact.Mask) || cut.MatchString(t) {
			return false
		}
	}
	return true
}

// cut is what the events put at the end of a text that is too long.
var cut = regexp.MustCompile(`\.\.\. \(\d+ bytes\)$`)

// curl is the command that makes the request again, once the variables in the
// place of its secrets are set. partly: something of it is not there.
func curl(a asked) (line string, partly bool) {
	h := a.HTTP
	words := []string{"curl"}
	switch h.Method {
	case "", http.MethodGet:
	case http.MethodHead:
		words[0] += " --head"
	default:
		words[0] += " -X " + word(h.Method)
	}
	words[0] += " " + word(h.URL)
	words = append(words, options(h.Sent)...)
	partly = !whole(h.URL)
	if b := h.Request; b != nil && b.Text != nil {
		words = append(words, "--data-raw "+word(*b.Text))
		partly = partly || !whole(*b.Text)
	} else if b != nil || a.SignIn {
		partly = true
	}
	return strings.Join(words, " \\\n  "), partly
}

// grpcurl is the same for gRPC. The messages of a stream follow each other on its
// standard input or, as here, in one argument.
func grpcurl(a asked) (line string, partly bool) {
	g := a.GRPC
	words := append([]string{"grpcurl"}, options(g.Sent)...)
	var data []string
	partly = a.SignIn || g.Asked > int64(len(g.Requests))
	for _, b := range g.Requests {
		if b.Text == nil {
			partly = true
			continue
		}
		data = append(data, *b.Text)
		partly = partly || !whole(*b.Text)
	}
	if len(data) > 0 {
		words = append(words, "-d "+word(strings.Join(data, " ")))
	}
	words = append(words, word(g.Target)+" "+word(g.Method))
	return strings.Join(words, " \\\n  "), partly
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// options are the headers for a command: a masked one has a variable of its name
// as the value. The name is checked, as it stands between double quotes, where a
// shell acts on it.
func options(headers [][2]string) (out []string) {
	for _, h := range headers {
		name, value := h[0], h[1]
		if value == redact.Mask && headerName.MatchString(name) {
			out = append(out, `-H "`+name+`: $`+strings.ToUpper(strings.ReplaceAll(name, "-", "_"))+`"`)
			continue
		}
		out = append(out, "-H "+word(name+": "+value))
	}
	return out
}
