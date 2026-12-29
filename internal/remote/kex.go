package remote

import (
	"errors"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
)

// postQuantum are the key exchanges that also keep recorded traffic from a
// quantum computer. Each joins a new method with X25519, so that it is never
// weaker than that. The library does not mark them; TestExchanges fails when
// it has one that is neither here nor among the classical ones there. Names
// that the library does not have yet are never offered.
var postQuantum = []string{
	ssh.KeyExchangeMLKEM768X25519,
	"sntrup761x25519-sha512", "sntrup761x25519-sha512@openssh.com", // golang/go#84267
}

// exchanges are the key exchanges that sidera offers: those that the library
// offers by default, in its order, without the insecure ones; with require,
// only the post-quantum ones among them.
func exchanges(require bool) []string {
	var c ssh.Config
	c.SetDefaults()
	insecure := ssh.InsecureAlgorithms().KeyExchanges
	return slices.DeleteFunc(c.KeyExchanges, func(k string) bool {
		return slices.Contains(insecure, k) || require && !slices.Contains(postQuantum, k)
	})
}

// noExchange tells whether a login ended because the two sides have no key
// exchange in common: nothing but that was said yet.
func noExchange(err error) bool {
	var none *ssh.AlgorithmNegotiationError
	return errors.As(err, &none) && none.What == "key exchange"
}

// connected adds the event of a new connection: how its keys were agreed on,
// and the type of the key that the host showed.
func (p *Pool) connected(h *fleet.Host, c ssh.Conn) {
	m, ok := c.(ssh.AlgorithmsConnMetadata)
	if p.o.Events == nil || !ok {
		return
	}
	a := m.Algorithms()
	_ = p.o.Events.Emit("", event.HostConnect, map[string]any{ // a bus that is closed has no reader
		"host": h.Name, "key_exchange": a.KeyExchange, "host_key": a.HostKey, "post_quantum": slices.Contains(postQuantum, a.KeyExchange),
	})
}
