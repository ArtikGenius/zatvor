// Package ipcountry maps an IP address to its ISO 3166 country code using a
// geoip.dat file (the V2Ray GeoIPList format).
//
// The bundled v2fly file holds about 1.4 million prefixes in 24 MB. A map of
// them costs about 100 MB and the generic protobuf decoder allocates four
// times that on the way, against the 60 MB of the whole daemon (spec section
// 12). So Load reads the wire format directly, flattens the prefixes into
// sorted, non-overlapping ranges (adjacent ranges of one country merge) and
// keeps only their start addresses and country indexes: a few MB, searched
// with a binary search.
package ipcountry

import (
	"cmp"
	"fmt"
	"net/netip"
	"os"
	"runtime/debug"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"google.golang.org/protobuf/encoding/protowire"
)

// none is the index of a range that belongs to no country.
const none = 0xFFFF

// DB answers country lookups. It is immutable after Load.
type DB struct {
	codes []string
	v4    table4
	v6    table6
}

// A table is the sorted start addresses of its ranges; range i runs to the
// start of range i+1 (the last one to the end of the family). The first
// range starts at the lowest address.
type (
	table4 struct {
		start []uint32
		idx   []uint16
	}
	table6 struct {
		start []u128
		idx   []uint16
	}
)

// u128 is an IPv6 address as a number; IPv4 addresses are the low 32 bits.
type u128 struct{ hi, lo uint64 }

func (a u128) cmp(b u128) int {
	if c := cmp.Compare(a.hi, b.hi); c != 0 {
		return c
	}
	return cmp.Compare(a.lo, b.lo)
}

// inc is a+1 and whether it did not wrap around.
func (a u128) inc() (u128, bool) {
	a.lo++
	if a.lo == 0 {
		a.hi++
		if a.hi == 0 {
			return a, false
		}
	}
	return a, true
}

// A prefix as it was read: kept small, there are over a million of them.
type (
	pfx4 struct {
		start uint32
		bits  uint8
		idx   uint16
	}
	pfx6 struct {
		hi, lo uint64
		bits   uint8
		idx    uint16
	}
)

// interval is what the sweep needs of a prefix.
type interval interface {
	span() (start, end u128)
	prefixLen() uint8
	country() uint16
}

func (p pfx4) span() (u128, u128) {
	return u128{0, uint64(p.start)}, u128{0, uint64(p.start | uint32(uint64(1)<<(32-p.bits)-1))}
}
func (p pfx4) prefixLen() uint8 { return p.bits }
func (p pfx4) country() uint16  { return p.idx }

func (p pfx6) span() (u128, u128) {
	s := u128{p.hi, p.lo}
	switch {
	case p.bits >= 128:
		return s, s
	case p.bits >= 64:
		return s, u128{p.hi, p.lo | (uint64(1)<<(128-p.bits) - 1)}
	default:
		return s, u128{p.hi | (uint64(1)<<(64-p.bits) - 1), ^uint64(0)}
	}
}
func (p pfx6) prefixLen() uint8 { return p.bits }
func (p pfx6) country() uint16  { return p.idx }

// Load reads geoip.dat at path. Only entries tagged with a two-letter
// A-Z country code are kept; "PRIVATE" and other tags are skipped. Where
// prefixes overlap the longest one wins; the same prefix twice keeps the
// first entry's country.
func Load(path string) (*DB, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ipcountry: %w", err)
	}
	var (
		db     = &DB{}
		p4     []pfx4
		p6     []pfx6
		byCode = map[string]uint16{}
	)
	bad := fmt.Errorf("ipcountry: decode geoip: malformed")
	for b := raw; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, bad
		}
		b = b[n:]
		if num != 1 || typ != protowire.BytesType { // GeoIPList.entry
			if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
				return nil, bad
			}
			b = b[n:]
			continue
		}
		entry, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return nil, bad
		}
		b = b[n:]
		code, ok := entryCode(entry)
		if !ok {
			return nil, bad
		}
		if !isCountry(code) {
			continue
		}
		idx, seen := byCode[code]
		if !seen {
			if len(db.codes) >= none {
				continue
			}
			idx = uint16(len(db.codes))
			byCode[code] = idx
			db.codes = append(db.codes, code)
		}
		for e := entry; len(e) > 0; {
			num, typ, n := protowire.ConsumeTag(e)
			if n < 0 {
				return nil, bad
			}
			e = e[n:]
			if num == 2 && typ == protowire.BytesType { // GeoIP.cidr
				c, n := protowire.ConsumeBytes(e)
				if n < 0 {
					return nil, bad
				}
				e = e[n:]
				ip, bits, ok := parseCIDR(c)
				if !ok {
					return nil, bad
				}
				a, ok := netip.AddrFromSlice(ip)
				if !ok {
					continue
				}
				pf, err := a.Prefix(int(bits))
				if err != nil {
					continue
				}
				if a = pf.Addr(); a.Is4() {
					v := a.As4()
					p4 = append(p4, pfx4{uint32(v[0])<<24 | uint32(v[1])<<16 | uint32(v[2])<<8 | uint32(v[3]), uint8(pf.Bits()), idx})
				} else {
					v := a.As16()
					p6 = append(p6, pfx6{be64(v[:8]), be64(v[8:]), uint8(pf.Bits()), idx})
				}
				continue
			}
			if n = protowire.ConsumeFieldValue(num, typ, e); n < 0 {
				return nil, bad
			}
			e = e[n:]
		}
	}
	raw = nil
	s4, i4 := flatten(p4)
	p4 = nil
	db.v4 = table4{idx: slices.Clone(i4)}
	for _, s := range s4 {
		if s.lo > 0xFFFFFFFF { // the "after 255.255.255.255" boundary
			db.v4.idx = db.v4.idx[:len(db.v4.start)]
			break
		}
		db.v4.start = append(db.v4.start, uint32(s.lo))
	}
	db.v4.start = slices.Clip(db.v4.start)
	s6, i6 := flatten(p6)
	db.v6 = table6{start: slices.Clone(s6), idx: slices.Clone(i6)}
	return db, nil
}

// entryCode is the country_code (field 1) of one GeoIP message.
func entryCode(entry []byte) (string, bool) {
	for e := entry; len(e) > 0; {
		num, typ, n := protowire.ConsumeTag(e)
		if n < 0 {
			return "", false
		}
		e = e[n:]
		if num == 1 && typ == protowire.BytesType {
			s, n := protowire.ConsumeBytes(e)
			return string(s), n >= 0
		}
		if n = protowire.ConsumeFieldValue(num, typ, e); n < 0 {
			return "", false
		}
		e = e[n:]
	}
	return "", true
}

// parseCIDR reads ip (field 1) and prefix (field 2) of one CIDR message.
func parseCIDR(c []byte) (ip []byte, bits uint64, ok bool) {
	for len(c) > 0 {
		num, typ, n := protowire.ConsumeTag(c)
		if n < 0 {
			return nil, 0, false
		}
		c = c[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			ip, n = protowire.ConsumeBytes(c)
		case num == 2 && typ == protowire.VarintType:
			bits, n = protowire.ConsumeVarint(c)
		default:
			n = protowire.ConsumeFieldValue(num, typ, c)
		}
		if n < 0 {
			return nil, 0, false
		}
		c = c[n:]
	}
	return ip, bits, true
}

func be64(b []byte) uint64 {
	var v uint64
	for _, x := range b[:8] {
		v = v<<8 | uint64(x)
	}
	return v
}

// flatten turns prefixes into the boundary list of non-overlapping ranges
// (start, country), merging neighbours of one country. Prefixes nest or are
// disjoint, so one sweep in start order, outer prefix first, with a stack of
// the prefixes that are open does it.
func flatten[T interval](ps []T) ([]u128, []uint16) {
	slices.SortStableFunc(ps, func(a, b T) int {
		sa, _ := a.span()
		sb, _ := b.span()
		if c := sa.cmp(sb); c != 0 {
			return c
		}
		return cmp.Compare(a.prefixLen(), b.prefixLen())
	})
	var (
		starts = []u128{{}}
		idxs   = []uint16{none}
		stack  []T
	)
	emit := func(pos u128, idx uint16) {
		if last := len(starts) - 1; starts[last] == pos {
			idxs[last] = idx // a later range from the same address replaces it
			if last > 0 && idxs[last-1] == idx {
				starts, idxs = starts[:last], idxs[:last]
			}
		} else if idxs[last] != idx {
			starts, idxs = append(starts, pos), append(idxs, idx)
		}
	}
	below := func() uint16 {
		if len(stack) == 0 {
			return none
		}
		return stack[len(stack)-1].country()
	}
	closeTop := func() {
		_, end := stack[len(stack)-1].span()
		stack = stack[:len(stack)-1]
		if next, ok := end.inc(); ok {
			emit(next, below())
		}
	}
	var prevStart u128
	var prevLen uint8
	for i, p := range ps {
		s, _ := p.span()
		if i > 0 && s == prevStart && p.prefixLen() == prevLen {
			continue // the same prefix again: the first entry keeps it
		}
		prevStart, prevLen = s, p.prefixLen()
		for len(stack) > 0 {
			_, end := stack[len(stack)-1].span()
			if end.cmp(s) >= 0 {
				break
			}
			closeTop()
		}
		stack = append(stack, p)
		emit(s, p.country())
	}
	for len(stack) > 0 {
		closeTop()
	}
	return starts, idxs
}

func isCountry(code string) bool {
	if len(code) != 2 {
		return false
	}
	for i := 0; i < 2; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}

// Country returns the upper-case country code of ip, or "" when it is
// unknown, private or not in the file.
func (d *DB) Country(ip netip.Addr) string {
	if d == nil || !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	var idx uint16
	if ip.Is4() {
		v := ip.As4()
		x := uint32(v[0])<<24 | uint32(v[1])<<16 | uint32(v[2])<<8 | uint32(v[3])
		i := sort.Search(len(d.v4.start), func(i int) bool { return d.v4.start[i] > x }) - 1
		if i < 0 {
			return ""
		}
		idx = d.v4.idx[i]
	} else {
		v := ip.As16()
		x := u128{be64(v[:8]), be64(v[8:])}
		i := sort.Search(len(d.v6.start), func(i int) bool { return d.v6.start[i].cmp(x) > 0 }) - 1
		if i < 0 {
			return ""
		}
		idx = d.v6.idx[i]
	}
	if idx == none {
		return ""
	}
	return d.codes[idx]
}

// Deferred returns a lookup and the function that loads path for it. The
// lookup never touches the file and never waits: it answers "" until load
// has finished (and for good if the file cannot be read), so it is safe to
// call under a lock. load runs once; later calls return at once. When it is
// done it hands the memory it needed on the way back to the system, so the
// daemon does not stay at the peak.
func Deferred(path string) (lookup func(netip.Addr) string, load func()) {
	var (
		once sync.Once
		db   atomic.Pointer[DB]
	)
	lookup = func(ip netip.Addr) string { return db.Load().Country(ip) }
	load = func() {
		once.Do(func() {
			if d, err := Load(path); err == nil {
				db.Store(d)
			}
			debug.FreeOSMemory()
		})
	}
	return lookup, load
}
