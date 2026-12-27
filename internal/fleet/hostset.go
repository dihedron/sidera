package fleet

import (
	"cmp"
	"fmt"
	"slices"
)

// HostSet is an ordered set of hosts without duplicates. Set operations give
// fleet order (runtime hosts last, in creation order); Sorted and Filter
// keep the order they are given. The zero value is empty.
type HostSet struct {
	hosts []*Host
}

// NewHostSet makes a set of the given hosts, in fleet order; nil hosts
// and duplicates are dropped.
func NewHostSet(hosts ...*Host) HostSet {
	out := make([]*Host, 0, len(hosts))
	for _, h := range hosts {
		if h != nil && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b *Host) int { return cmp.Compare(a.ord, b.ord) })
	return HostSet{hosts: out}
}

// Hosts is the hosts of the set, in its order.
func (s HostSet) Hosts() []*Host { return slices.Clone(s.hosts) }

// Len is the number of hosts.
func (s HostSet) Len() int { return len(s.hosts) }

// Contains says whether h is in the set.
func (s HostSet) Contains(h *Host) bool { return h != nil && slices.Contains(s.hosts, h) }

// Union is the hosts in either set.
func (s HostSet) Union(o HostSet) HostSet {
	return NewHostSet(append(slices.Clone(s.hosts), o.hosts...)...)
}

// Intersect is the hosts in both sets.
func (s HostSet) Intersect(o HostSet) HostSet {
	return NewHostSet(s.filter(o.Contains)...)
}

// Minus is the hosts of s that are not in o.
func (s HostSet) Minus(o HostSet) HostSet {
	return NewHostSet(s.filter(func(h *Host) bool { return !o.Contains(h) })...)
}

// Filter is the hosts for which keep is true, in the set's order.
func (s HostSet) Filter(keep func(*Host) bool) HostSet { return HostSet{hosts: s.filter(keep)} }

// filter gives the hosts that keep accepts, in the order of the set.
func (s HostSet) filter(keep func(*Host) bool) []*Host {
	var out []*Host
	for _, h := range s.hosts {
		if keep(h) {
			out = append(out, h)
		}
	}
	return out
}

// Sorted is the set in the order of compare (stable).
func (s HostSet) Sorted(compare func(a, b *Host) int) HostSet {
	out := slices.Clone(s.hosts)
	slices.SortStableFunc(out, compare)
	return HostSet{hosts: out}
}

// Size is the size of a batch: a number of hosts, or a percentage of the
// whole set (rounded up, at least one host). Exactly one is set.
type Size struct {
	Count   int
	Percent int
}

// of is the size of a batch of total hosts. A percentage is rounded up and is
// at least one host, so that a small fleet still advances.
func (z Size) of(total int) (int, error) {
	switch {
	case z.Count > 0 && z.Percent == 0:
		return z.Count, nil
	case z.Count == 0 && z.Percent > 0 && z.Percent <= 100:
		return max(1, (total*z.Percent+99)/100), nil
	default:
		return 0, fmt.Errorf("invalid batch size %+v: a count above 0 or a percentage from 1 to 100", z)
	}
}

// Batches splits the set, in its order, for a rolling update (spec §7): one
// batch per size, the last size repeating until every host is placed; with
// no sizes, one batch of everything. [1, 25%] is a canary of one host, then
// quarters.
func (s HostSet) Batches(sizes ...Size) ([]HostSet, error) {
	if len(sizes) == 0 {
		sizes = []Size{{Percent: 100}}
	}
	counts := make([]int, len(sizes))
	for i, z := range sizes {
		n, err := z.of(len(s.hosts))
		if err != nil {
			return nil, err
		}
		counts[i] = n
	}
	var out []HostSet
	for i, rest := 0, s.hosts; len(rest) > 0; i++ {
		n := min(counts[min(i, len(counts)-1)], len(rest))
		out = append(out, HostSet{hosts: slices.Clone(rest[:n])})
		rest = rest[n:]
	}
	return out, nil
}
