// Package lsp is the language server of sidera (.specs/sidera-language-server.md
// §4): it speaks the Language Server Protocol, over JSON-RPC, on an input and an
// output. What it knows of the language comes from internal/lang, which parses
// the modules and never runs them.
package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// The limits of a message: its body, and all its headers. A module has 4 MiB at
// most, which JSON may make several times longer.
const (
	maxBody    = 32 << 20
	maxHeaders = 8 << 10
)

// The error codes of JSON-RPC and of the protocol that the server uses.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeNotFound       = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeNotInitialized = -32002
	codeCancelled      = -32800
)

// message is a request, a notification (without an ID) or an answer.
type message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// answer is what the server says to a request: a result, null too, or an error.
type answer struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is an error with a code of the protocol.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Error is the text of the error.
func (e *rpcError) Error() string { return e.Message }

// readBody reads one message: headers, an empty line, and a body of
// Content-Length bytes. The error is io.EOF at the end of the input; after any
// other one nobody knows where the next message begins.
func readBody(r *bufio.Reader) ([]byte, error) {
	length, size := -1, 0
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && size == 0 && len(line) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("header: %w", noEOF(err))
		}
		if size += len(line); size > maxHeaders {
			return nil, errors.New("header: too long")
		}
		text := strings.TrimRight(string(line), "\r\n")
		if text == "" {
			break
		}
		name, value, ok := strings.Cut(text, ":")
		if !ok {
			return nil, fmt.Errorf("header: want NAME: VALUE, got %q", text)
		}
		if strings.EqualFold(name, "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 || n > maxBody {
				return nil, fmt.Errorf("Content-Length %q: want a number up to %d", strings.TrimSpace(value), maxBody)
			}
			length = n
		}
	}
	if length < 0 {
		return nil, errors.New("header: no Content-Length")
	}
	// The length is what somebody says: the memory follows what comes.
	body, err := io.ReadAll(io.LimitReader(r, int64(length)))
	if err == nil && len(body) < length {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, fmt.Errorf("body: %w", err)
	}
	return body, nil
}

// noEOF is err, with an end in the middle of a message named as such.
func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// write sends a message.
func write(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return err
}
