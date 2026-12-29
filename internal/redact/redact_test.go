package redact

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestString(t *testing.T) {
	r := New()
	r.Add("s3cr3t-pass")
	r.Add("tok_ABCDEF")
	for in, want := range map[string]string{
		"password=s3cr3t-pass":           "password=" + Mask,
		"s3cr3t-pass and tok_ABCDEF":     Mask + " and " + Mask,
		"nothing here":                   "nothing here",
		"s3cr3t-pass-s3cr3t-pass":        Mask + "-" + Mask,
		"prefix tok_ABCDEFG with a tail": "prefix " + Mask + "G with a tail",
	} {
		if got := r.String(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// a secret that contains another is masked whole, not around the shorter one
func TestOverlapping(t *testing.T) {
	r := New()
	r.Add("abcd")
	r.Add("xxabcdyy")
	if got := r.String("1 xxabcdyy 2 abcd 3"); got != "1 "+Mask+" 2 "+Mask+" 3" {
		t.Errorf("got %q", got)
	}
}

// values shorter than MinLen would mask ordinary text, so they are not masked
// in free text; Field still masks them
func TestShortValues(t *testing.T) {
	r := New()
	r.Add("")
	r.Add("ab")
	if got := r.String("ab cab"); got != "ab cab" {
		t.Errorf("got %q", got)
	}
	if r.Len() != 0 {
		t.Errorf("%d values registered", r.Len())
	}
}

func TestSensitiveName(t *testing.T) {
	r := New()
	for name, want := range map[string]bool{
		"db_password":   true,
		"API_TOKEN":     true,
		"client_secret": true,
		"ssh_key":       true,
		"keyboard":      false,
		"hostname":      false,
		"Password":      true,
	} {
		if got := r.Sensitive(name); got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
	r = New("*pin*")
	if !r.Sensitive("card_pin") || r.Sensitive("db_password") {
		t.Error("custom patterns replace the defaults")
	}
}

func TestField(t *testing.T) {
	r := New()
	if got := r.Field("db_password", "ab"); got != Mask {
		t.Errorf("a sensitive name: %q", got)
	}
	if got := r.Field("hostname", "web-01"); got != "web-01" {
		t.Errorf("an ordinary name: %q", got)
	}
	r.Add("web-01-secret")
	if got := r.Field("hostname", "x web-01-secret"); got != "x "+Mask {
		t.Errorf("a registered value under an ordinary name: %q", got)
	}
}

// a secret split across writes is still masked, and nothing is lost
func TestWriterSplit(t *testing.T) {
	r := New()
	r.Add("s3cr3t-pass")
	text := "before s3cr3t-pass middle s3cr3t-pass after"
	for split := 0; split <= len(text); split++ {
		var out bytes.Buffer
		w := r.Writer(&out)
		if _, err := w.Write([]byte(text[:split])); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text[split:])); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if out.String() != r.String(text) {
			t.Fatalf("split at %d: got %q", split, out.String())
		}
	}
}

// one byte at a time, as a slow stream delivers it
func TestWriterBytes(t *testing.T) {
	r := New()
	r.Add("tok_ABCDEF")
	var out bytes.Buffer
	w := r.Writer(&out)
	for _, b := range []byte("a tok_ABCDEF b tok_ABCDE") {
		if _, err := w.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a "+Mask+" b tok_ABCDE" {
		t.Errorf("got %q", out.String())
	}
}

// a value registered after the writer was made is masked in later output
func TestWriterLateAdd(t *testing.T) {
	r := New()
	var out bytes.Buffer
	w := r.Writer(&out)
	r.Add("late-secret")
	if _, err := w.Write([]byte("x late-secret y")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "late-secret") {
		t.Errorf("got %q", out.String())
	}
}

func TestWriterClosed(t *testing.T) {
	r := New()
	var out bytes.Buffer
	w := r.Writer(&out)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Error("a write after Close succeeded")
	}
	if err := w.Close(); err != nil {
		t.Errorf("a second Close: %v", err)
	}
}

// tokens of the server's API are masked by their form alone, also when a
// stream breaks them, and what only begins like one is not lost
func TestToken(t *testing.T) {
	token := TokenPrefix + strings.Repeat("AZ27", 13)
	r := New()
	text := "a " + token + ", sidera_session " + token[:40] + " s" + token + "B sidera_"
	want := "a " + Mask + ", sidera_session " + token[:40] + " s" + Mask + "B sidera_"
	for split := range text {
		if split == 1 {
			r.Add(token[:20]) // a part of it that is a secret leaves no rest behind
			want = strings.Replace(want, token[:40], Mask+token[20:40], 1)
		}
		var out bytes.Buffer
		w := r.Writer(&out)
		_, _ = w.Write([]byte(text[:split]))
		_, _ = w.Write([]byte(text[split:]))
		_ = w.Close()
		if out.String() != want || r.String(text) != want {
			t.Fatalf("split at %d: %q, %q, want %q", split, out.String(), r.String(text), want)
		}
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errFailing }

var errFailing = &failError{}

type failError struct{}

func (*failError) Error() string { return "write failed" }

func TestWriterError(t *testing.T) {
	r := New()
	w := r.Writer(failing{})
	if _, err := w.Write([]byte(strings.Repeat("x", 100))); err == nil {
		if err := w.Close(); err == nil {
			t.Error("the error of the underlying writer was lost")
		}
	}
}

// concurrent Add and String/Writer calls must not race on r.values
func TestConcurrentAddAndString(t *testing.T) {
	r := New()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			for j := range 200 {
				r.Add(fmt.Sprintf("secret-%d-%d-%s", id, j, strings.Repeat("x", j%7)))
			}
		}(i)
		go func(id int) {
			defer wg.Done()
			for j := range 200 {
				_ = r.String(fmt.Sprintf("msg secret-%d-%d-xx end", id, j))
			}
		}(i)
	}
	wg.Wait()
}

// FuzzRedact: whatever the text, the secret and the split, no registered
// value survives, and the stream gives what String gives.
func FuzzRedact(f *testing.F) {
	f.Add("a s3cr3t-pass b", "s3cr3t-pass", 3)
	f.Add("aaaa", "aaaa", 2)
	f.Add("abababab", "abab", 5)
	f.Add("", "longsecret", 0)
	f.Fuzz(func(t *testing.T, text, secret string, split int) {
		r := New()
		r.Add(secret)
		got := r.String(text)
		// a secret made of mask characters cannot be told from the mask
		if len(secret) >= MinLen && !strings.Contains(secret, "*") && strings.Contains(got, secret) {
			t.Fatalf("%q survives in %q", secret, got)
		}
		if split < 0 {
			split = -split
		}
		if len(text) > 0 {
			split %= len(text) + 1
		} else {
			split = 0
		}
		var out bytes.Buffer
		w := r.Writer(&out)
		_, _ = w.Write([]byte(text[:split]))
		_, _ = w.Write([]byte(text[split:]))
		_ = w.Close()
		if out.String() != got {
			t.Fatalf("stream %q, string %q", out.String(), got)
		}
	})
}
