package remote

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

const (
	// maxHeader bounds the line before a record's value.
	maxHeader = 256
	// maxRecords bounds the records of one scriptlet, values included.
	maxRecords = 16 << 20
)

var headerPattern = regexp.MustCompile(`^(begin|out|changed|diff|log|warn|fail) ([A-Za-z0-9_.+-]{1,128}) ([0-9]{1,9})$`)

// errProtocol is a record that breaks the framing.
var errProtocol = errors.New("broken result record")

// parser separates the records in a scriptlet's standard output (spec §10)
// from everything else, which goes to raw. The nonce is unguessable, so that
// the output of a command cannot hold a record. What comes before the
// begin record is the noise of the login shell, and is dropped.
type parser struct {
	mark  []byte // "@@SR:<nonce> "
	raw   io.Writer
	buf   []byte
	begun bool
	size  int
	err   error

	records []*pluginv1.Record
}

func newParser(nonce string, raw io.Writer) *parser {
	return &parser{mark: []byte("@@SR:" + nonce + " "), raw: raw}
}

// Write always takes everything; errors are kept for close, so that a
// broken record does not stop the scriptlet with a closed pipe.
func (p *parser) Write(b []byte) (int, error) {
	if p.err == nil {
		p.buf = append(p.buf, b...)
		p.err = p.scan()
	}
	return len(b), nil
}

// emit passes on output that is not a record. What comes before the first
// record, such as the greeting of a login shell, is dropped.
func (p *parser) emit(b []byte) error {
	if !p.begun || len(b) == 0 {
		return nil
	}
	_, err := p.raw.Write(b)
	return err
}

// scan takes all the whole records out of the buffer, and passes on the text
// between them. What may be the beginning of a record stays in the buffer
// until the rest of it comes. The host is not trusted: the size of a header,
// of a value and of all the records together is limited.
func (p *parser) scan() error {
	for {
		i := bytes.Index(p.buf, p.mark)
		if i < 0 {
			// hold back what may be the start of a mark
			keep := min(len(p.buf), len(p.mark)-1)
			for keep > 0 && !bytes.HasPrefix(p.mark, p.buf[len(p.buf)-keep:]) {
				keep--
			}
			err := p.emit(p.buf[:len(p.buf)-keep])
			p.buf = append(p.buf[:0], p.buf[len(p.buf)-keep:]...)
			return err
		}
		if err := p.emit(p.buf[:i]); err != nil {
			return err
		}
		p.buf = p.buf[i:]
		rest := p.buf[len(p.mark):]
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			if len(rest) > maxHeader {
				return fmt.Errorf("%w: no end of header", errProtocol)
			}
			return nil
		}
		m := headerPattern.FindSubmatch(rest[:nl])
		if m == nil {
			return fmt.Errorf("%w: header %.100q", errProtocol, rest[:nl])
		}
		n, _ := strconv.Atoi(string(m[3])) // at most nine digits
		if p.size+n > maxRecords {
			return fmt.Errorf("%w: records larger than %d bytes", errProtocol, maxRecords)
		}
		value := rest[nl+1:]
		if len(value) < n+1 {
			return nil
		}
		if value[n] != '\n' {
			return fmt.Errorf("%w: %s %s is not %d bytes long", errProtocol, m[1], m[2], n)
		}
		if string(m[1]) == "begin" {
			p.begun = true
		} else {
			p.size += n + maxHeader
			p.records = append(p.records, &pluginv1.Record{Type: string(m[1]), Key: string(m[2]), Value: bytes.Clone(value[:n])})
		}
		p.buf = value[n+1:]
	}
}

// close ends the stream: a record cut short is an error, the start of a mark
// is ordinary output.
func (p *parser) close() error {
	if p.err != nil {
		return p.err
	}
	if bytes.HasPrefix(p.buf, p.mark) {
		return fmt.Errorf("%w: cut short", errProtocol)
	}
	return p.emit(p.buf)
}

// capped keeps the first max bytes of what is written to it.
type capped struct {
	bytes.Buffer
	max       int
	truncated bool
}

// Write keeps what fits and drops the rest, but says that it took all: the
// command that writes must not fail for it.
func (c *capped) Write(b []byte) (int, error) {
	n := len(b)
	if room := c.max - c.Len(); n > room {
		b, c.truncated = b[:room], true
	}
	c.Buffer.Write(b)
	return n, nil
}
