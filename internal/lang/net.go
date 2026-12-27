package lang

import (
	"errors"
	"fmt"
	"math/big"
	"net/netip"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// netModule is _net, what @std//net.star reads addresses with. Only the
// modules of @std have it.
func netModule() *starlarkstruct.Module {
	is := func(want func(netip.Addr) bool) func(string, int) (starlark.Value, error) {
		return func(s string, _ int) (starlark.Value, error) {
			a, err := netip.ParseAddr(s)
			return starlark.Bool(err == nil && want(a)), nil
		}
	}
	m := starlark.StringDict{
		"contains": starlark.NewBuiltin("net.contains", netContains),
		"host":     netFunc("host", "net", true, netHost),
		"netmask":  netFunc("netmask", "net", false, netMask),
		"prefix":   netFunc("prefix", "net", false, netPrefix),
		"is_ipv4":  netFunc("is_ipv4", "text", false, is(netip.Addr.Is4)),
		"is_ipv6":  netFunc("is_ipv6", "text", false, is(netip.Addr.Is6)),
	}
	return &starlarkstruct.Module{Name: "_net", Members: m}
}

// netFunc is a function of one text and, with n, of a number.
func netFunc(name, param string, n bool, f func(string, int) (starlark.Value, error)) *starlark.Builtin {
	return starlark.NewBuiltin("net."+name, func(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if u := unknownOf(thr, args...); u != nil {
			return u, nil
		}
		var (
			s   string
			i   int
			err error
		)
		if n {
			err = starlark.UnpackArgs(b.Name(), args, kwargs, param, &s, "n", &i)
		} else {
			err = starlark.UnpackArgs(b.Name(), args, kwargs, param, &s)
		}
		if err != nil {
			return nil, err
		}
		v, err := f(s, i)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		return v, nil
	})
}

// parseNet reads a network. Bits of the address beyond the prefix are
// dropped, so 10.0.0.7/24 is 10.0.0.0/24.
func parseNet(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return p, fmt.Errorf("%q is not a network, such as 10.0.0.0/24 or fd00::/64", s)
	}
	return p.Masked(), nil
}

// netContains is net.contains(net, address).
func netContains(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if u := unknownOf(thr, args...); u != nil {
		return u, nil
	}
	var network, address string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "net", &network, "address", &address); err != nil {
		return nil, err
	}
	p, err := parseNet(network)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	a, err := netip.ParseAddr(address)
	if err != nil || a.Zone() != "" {
		return nil, fmt.Errorf("%s: %q is not an address, such as 10.0.0.1 or fd00::1", b.Name(), address)
	}
	return starlark.Bool(p.Contains(a)), nil
}

// netHost is the address n places after the first one of the network, or,
// with a negative n, before its end: -1 is the last.
func netHost(s string, n int) (starlark.Value, error) {
	p, err := parseNet(s)
	if err != nil {
		return nil, err
	}
	size := new(big.Int).Lsh(big.NewInt(1), uint(p.Addr().BitLen()-p.Bits())) // #nosec G115 -- between 0 and 128
	at := big.NewInt(int64(n))
	if n < 0 {
		at.Add(at, size)
	}
	if at.Sign() < 0 || at.Cmp(size) >= 0 {
		return nil, fmt.Errorf("%s has %s addresses: none is number %d", p, size, n)
	}
	raw := p.Addr().AsSlice()
	a, ok := netip.AddrFromSlice(at.Add(at, new(big.Int).SetBytes(raw)).FillBytes(raw))
	if !ok {
		return nil, errors.New("not an address")
	}
	return starlark.String(a.String()), nil
}

// netMask is the mask of a network, written as an address: 255.255.255.0 for
// a /24.
func netMask(s string, _ int) (starlark.Value, error) {
	p, err := parseNet(s)
	if err != nil {
		return nil, err
	}
	raw := p.Addr().AsSlice()
	for i := range raw {
		raw[i] = 0xff
	}
	ones, _ := netip.AddrFromSlice(raw)
	return starlark.String(netip.PrefixFrom(ones, p.Bits()).Masked().Addr().String()), nil
}

// netPrefix is the length of the prefix of a network: 24 for a /24.
func netPrefix(s string, _ int) (starlark.Value, error) {
	p, err := parseNet(s)
	if err != nil {
		return nil, err
	}
	return starlark.MakeInt(p.Bits()), nil
}
