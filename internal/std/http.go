package std

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

// maxBody caps the answer of http.get and http.request.
const maxBody = 4 << 20

type getIn struct {
	URL     string                `sidera:"url,required" doc:"the URL, http or https"`
	Headers map[string]string     `sidera:"headers" doc:"headers to send"`
	Secrets map[string]sdk.Secret `sidera:"secret_headers" doc:"headers that are secrets, such as Authorization"`
	OK      []int                 `sidera:"ok_codes" doc:"statuses that are a success (default: 200 to 299)"`
	CA      string                `sidera:"ca,project_file" doc:"a file of the project with the PEM certificates to trust for https, instead of the system's"`
	CAPEM   string                `sidera:"ca_pem" doc:"the PEM certificates to trust for https, as text: instead of ca"`
	User    string                `sidera:"user" doc:"the user of HTTP basic authentication"`
	Pass    sdk.Secret            `sidera:"password" doc:"its password"`
}

type requestIn struct {
	URL     string                `sidera:"url,required" doc:"the URL, http or https"`
	Method  string                `sidera:"method,enum=GET|HEAD|POST|PUT|PATCH|DELETE,default=POST" doc:"the HTTP method"`
	Headers map[string]string     `sidera:"headers" doc:"headers to send"`
	Secrets map[string]sdk.Secret `sidera:"secret_headers" doc:"headers that are secrets, such as Authorization"`
	Body    *string               `sidera:"body" doc:"as text"`
	SBody   sdk.Secret            `sidera:"secret_body" doc:"the body, as a secret, such as a template.render of secrets: instead of body"`
	OK      []int                 `sidera:"ok_codes" doc:"statuses that are a success (default: 200 to 299)"`
	CA      string                `sidera:"ca,project_file" doc:"a file of the project with the PEM certificates to trust for https, instead of the system's"`
	CAPEM   string                `sidera:"ca_pem" doc:"the PEM certificates to trust for https, as text: instead of ca"`
	User    string                `sidera:"user" doc:"the user of HTTP basic authentication"`
	Pass    sdk.Secret            `sidera:"password" doc:"its password"`
}

type responseOut struct {
	Status  int               `sidera:"status" doc:"the HTTP status of the answer"`
	Headers map[string]string `sidera:"headers" doc:"names in lower case"`
	Body    string            `sidera:"body" doc:"as text; bytes that are not UTF-8 are replaced"`
}

// httpOps are the requests that the controller sends itself. http.get reads,
// as HTTP says of GET; http.request may be any method, and acts.
func httpOps(e Env) []sdk.Operation {
	get := func(ctx sdk.Ctx, in getIn) (responseOut, error) {
		return request(ctx, requestIn{URL: in.URL, Method: http.MethodGet, Headers: in.Headers, Secrets: in.Secrets, OK: in.OK, CA: e.ca(in.CA), CAPEM: in.CAPEM, User: in.User, Pass: in.Pass})
	}
	return []sdk.Operation{
		sdk.LocalOp[getIn, responseOut]{
			Name: "get", Doc: doc("http.get"), Effect: sdk.Reads,
			Check: func(ctx sdk.Ctx, in getIn) (sdk.Plan[responseOut], error) {
				out, err := get(ctx, in)
				return sdk.Plan[responseOut]{Out: out}, err
			},
		},
		sdk.LocalOp[requestIn, responseOut]{
			Name: "request", Doc: doc("http.request"),
			Apply: func(ctx sdk.Ctx, in requestIn, _ sdk.Plan[responseOut]) (responseOut, error) {
				if in.SBody != nil {
					if in.Body != nil {
						return responseOut{}, invalid("body and secret_body: give one of them")
					}
					b := string(in.SBody)
					in.Body = &b
				}
				in.CA = e.ca(in.CA)
				return request(ctx, in)
			},
		},
	}
}

// ca is the path of a file of the project, or empty.
func (e Env) ca(path string) string {
	if path == "" {
		return ""
	}
	return e.local(path)
}

// checkURL accepts http and https only. The error does not repeat the URL,
// which may hold a password.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return invalid("url: want http:// or https://")
	}
	return nil
}

// open sends a request; the caller closes the body.
func open(ctx context.Context, in requestIn) (*http.Response, error) {
	if err := checkURL(in.URL); err != nil {
		return nil, err
	}
	body := ""
	if in.Body != nil {
		body = *in.Body
	}
	r, err := http.NewRequestWithContext(ctx, in.Method, in.URL, strings.NewReader(body))
	if err != nil {
		return nil, invalid("%v", err)
	}
	for k, v := range in.Headers {
		r.Header.Set(k, v)
	}
	for k, v := range in.Secrets {
		r.Header.Set(k, string(v))
	}
	if (in.User == "") != (in.Pass == nil) {
		return nil, invalid("user and password: give both, or neither")
	}
	secrets := in.Secrets
	if in.User != "" {
		r.SetBasicAuth(in.User, string(in.Pass))
		// dropped on a redirect to another host, as the secret headers are
		secrets = maps.Clone(secrets)
		if secrets == nil {
			secrets = map[string]sdk.Secret{}
		}
		secrets["Authorization"] = in.Pass
	}
	transport := http.DefaultTransport
	if in.CA != "" && in.CAPEM != "" {
		return nil, invalid("ca and ca_pem: give one of them")
	}
	if in.CA != "" || in.CAPEM != "" {
		b, from := []byte(in.CAPEM), "ca_pem"
		if in.CA != "" {
			var err error
			if b, err = readLocal(in.CA); err != nil {
				return nil, err
			}
			from = "ca: " + in.CA
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(b) {
			return nil, invalid("no PEM certificate in %s", from)
		}
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		transport = t
	}
	// a body that is a secret is one as a whole, whatever its fields are called
	client := &http.Client{CheckRedirect: checkRedirect(secrets), Transport: sdk.HTTPRecorder{
		Next: transport, SignIn: func(*http.Request) bool { return in.SBody != nil },
	}}
	resp, err := client.Do(r) //nolint:bodyclose // the caller does
	if err != nil {
		return nil, sdk.Errorf("http", "%v", unsigned(err))
	}
	return resp, nil
}

// unsigned is the error of a request without the parameters of its address: after
// a redirect that is one that the course never named, and a store of files signs
// such an address, which then is as good as a password.
func unsigned(err error) error {
	var failed *url.Error
	if !errors.As(err, &failed) {
		return err
	}
	address, _, _ := strings.Cut(failed.URL, "?")
	return &url.Error{Op: failed.Op, URL: address, Err: failed.Err}
}

// checkRedirect gives the rule for redirects: at most ten, never from https
// to http, and the secret headers stay with the host and the scheme that the
// course named.
func checkRedirect(secrets map[string]sdk.Secret) func(*http.Request, []*http.Request) error {
	return func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("more than 10 redirects")
		}
		first := via[0].URL
		if first.Scheme == "https" && next.URL.Scheme != "https" {
			return fmt.Errorf("redirect from https to %s is not allowed", next.URL.Scheme)
		}
		// the library keeps custom headers on a redirect to another host
		if next.URL.Host != first.Host || next.URL.Scheme != first.Scheme {
			for k := range secrets {
				next.Header.Del(k)
			}
		}
		return nil
	}
}

// request sends a request and reads the answer, up to maxBody bytes. A status
// outside in.OK, or outside 200 to 299 when in.OK is empty, is an error with
// the start of the body, where servers say why. The names of the headers come
// back in lower case.
func request(ctx context.Context, in requestIn) (responseOut, error) {
	resp, err := open(ctx, in)
	if err != nil {
		return responseOut{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return responseOut{}, sdk.Errorf("http", "%s: %v", in.URL, err)
	}
	if len(b) > maxBody {
		return responseOut{}, sdk.Errorf("too_large", "%s: the answer is larger than %d bytes", in.URL, maxBody)
	}
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if len(in.OK) > 0 {
		ok = slices.Contains(in.OK, resp.StatusCode)
	}
	if !ok {
		said := strings.TrimSpace(strings.ToValidUTF8(string(b[:min(len(b), 300)]), ""))
		if said != "" {
			said = ": " + said
		}
		return responseOut{}, sdk.Errorf("http_status", "%s %s: %s%s", in.Method, in.URL, resp.Status, said)
	}
	out := responseOut{Status: resp.StatusCode, Headers: map[string]string{}, Body: string(b)}
	for k, v := range resp.Header {
		out.Headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return out, nil
}

type downloadIn struct {
	URL      string                `sidera:"url,required" doc:"the URL, http or https"`
	Dest     sdk.Path              `sidera:"dest,required" doc:"the file on the host; its directory must exist"`
	SHA256   string                `sidera:"sha256" doc:"its checksum, required unless insecure"`
	Insecure bool                  `sidera:"insecure" doc:"accept any content; a file that is there already is kept"`
	Via      string                `sidera:"via,enum=controller|target,default=controller" doc:"who downloads it; target needs curl or wget there, and curl if insecure over HTTPS"`
	Headers  map[string]sdk.Secret `sidera:"secret_headers" doc:"headers that are secrets, such as Authorization; controller only"`
	Mode     string                `sidera:"mode" doc:"octal, such as \"0755\" (default: as it is; 0644 for a new file)"`
	Owner    string                `sidera:"owner" doc:"its owner, by name or number"`
	Group    string                `sidera:"group" doc:"its group, by name or number"`
}

var sumPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fileDownload plans file.download. A checksum is needed, or insecure to do
// without; with insecure, a file that is there counts as the right one, as
// nothing says otherwise. The file is fetched by the host itself, or by the
// controller, which passes it on: only the controller sends secret headers,
// so that they do not appear on the host.
func fileDownload(ctx sdk.Ctx, h sdk.Host, in downloadIn) (p sdk.Plan[fileOut], _ func(*fileOut) error, err error) {
	if err := checkURL(in.URL); err != nil {
		return p, nil, err
	}
	want := strings.ToLower(in.SHA256)
	switch {
	case want == "" && !in.Insecure:
		return p, nil, invalid("want sha256, or insecure = True to accept any content")
	case want != "" && !sumPattern.MatchString(want):
		return p, nil, invalid("sha256: want 64 hexadecimal digits")
	case len(in.Headers) > 0 && in.Via == "target":
		return p, nil, invalid("secret_headers are for via = \"controller\"")
	}
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	s, err := look(ctx, h, in.Dest, true)
	if err == nil {
		err = s.regular(in.Dest)
	}
	if err != nil {
		return p, nil, err
	}
	p.Out = fileOut{Path: string(in.Dest), SHA256: want}
	same := s.Type == "file" && (want == "" || s.Sum == want)
	if same {
		p.Out.SHA256 = s.Sum
	}
	if s.Type == "file" {
		p.Diff = a.changes(in.Dest, s)
	}
	p.Changed = !same || p.Diff != ""
	if !same {
		p.Diff += fmt.Sprintf("%s: download %s\n", in.Dest, in.URL)
	}
	full := a.over(s, "644")
	return p, func(out *fileOut) error {
		switch {
		case same:
			return set(ctx, h, "attrs", in.Dest, a.mode, a.chown())
		case s.place(in.Dest) != nil:
			return s.place(in.Dest)
		case in.Via == "target":
			o, err := do(ctx, h, sdk.Script{Name: "file_download", Args: []string{in.URL, string(in.Dest), full.mode, full.chown(), want}})
			if err == nil {
				out.SHA256 = o.Get("sha256")
			}
			return err
		}
		return pass(ctx, h, in, want, full, out)
	}, nil
}

// pass downloads to the controller, checks and sends on.
func pass(ctx sdk.Ctx, h sdk.Host, in downloadIn, want string, a attributes, out *fileOut) error {
	resp, err := open(ctx, requestIn{URL: in.URL, Method: http.MethodGet, Secrets: in.Headers})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return sdk.Errorf("http_status", "GET %s: %s", in.URL, resp.Status)
	}
	f, err := os.CreateTemp("", "sidera-download-*")
	if err != nil {
		return sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return sdk.Errorf("http", "%s: %v", in.URL, err)
	}
	out.SHA256 = hex.EncodeToString(sum.Sum(nil))
	if want != "" && out.SHA256 != want {
		return sdk.Errorf("checksum", "%s has the checksum %s, not %s", in.URL, out.SHA256, want)
	}
	return put(ctx, h, f.Name(), string(in.Dest), a)
}
