package dbos

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

// KeySize is the size of the key that seals what a run records.
const KeySize = 32

// errSeal hides why a record did not open: a changed row, a moved one and a
// wrong key look the same.
var errSeal = errors.New("the record does not open: it was changed or moved, or state.key is another one")

// place is where a record belongs. It is authenticated with it, so that a
// record opens nowhere else.
type place struct {
	Run, Task string
	Position  int
	Kind      string // run, start, step or end
	Name      string
}

func (p place) bytes() []byte {
	b, _ := json.Marshal([]any{"sidera/1", p.Run, p.Task, p.Position, p.Kind, p.Name}) // strings and a number: never fails
	return b
}

// sealer seals records with AES-256-GCM.
type sealer struct{ aead cipher.AEAD }

// newSealer makes a sealer from a key of KeySize bytes. Each record gets a
// random nonce, which is kept with it.
func newSealer(key []byte) (sealer, error) {
	if len(key) != KeySize {
		return sealer{}, fmt.Errorf("state.key: want %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return sealer{}, fmt.Errorf("state.key: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return sealer{}, fmt.Errorf("state.key: %w", err)
	}
	return sealer{aead}, nil
}

// asIs is DBOS's serializer: what it stores are sealed strings already.
type asIs struct{}

func (asIs) Name() string { return "sidera" }

// Encode passes a string on. Anything else is refused: it would reach the
// database without a seal.
func (asIs) Encode(v any) (*string, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &x, nil
	}
	return nil, fmt.Errorf("cannot record a %T", v)
}

// Decode passes the string on; "" for a record without one.
func (asIs) Decode(s *string) (any, error) {
	if s == nil {
		return "", nil
	}
	return *s, nil
}

func (s sealer) seal(p place, plain []byte) string {
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nil, nil, plain, p.bytes())) //nolint:gosec // G407: the AEAD makes a random nonce itself
}

// open gives back what was sealed for the place p. All failures give the same
// error, as there is no telling a changed record from a wrong key.
func (s sealer) open(p place, sealed string) ([]byte, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(sealed)
	if err != nil || len(b) < s.aead.Overhead() {
		return nil, errSeal
	}
	plain, err := s.aead.Open(nil, nil, b, p.bytes())
	if err != nil {
		return nil, errSeal
	}
	if plain == nil {
		plain = []byte{}
	}
	return plain, nil
}
