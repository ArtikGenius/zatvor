// Package ipcountry maps an IP address to its ISO 3166 country code using a
// geoip.dat file (the V2Ray GeoIPList format).
package ipcountry

import (
	"fmt"
	"net/netip"
	"os"
	"sync"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

// DB answers country lookups. It is immutable after Load.
type DB struct {
	codes []string
	m     map[netip.Prefix]uint16 // index into codes
	// lens are the prefix lengths in use, longest first, per family.
	lens4, lens6 []int
}

// Load reads geoip.dat at path. Only entries tagged with a two-letter
// A-Z country code are kept; "PRIVATE" and other tags are skipped.
func Load(path string) (*DB, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ipcountry: %w", err)
	}
	var l geodata.GeoIPList
	if err := proto.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("ipcountry: decode geoip: %w", err)
	}
	db := &DB{m: map[netip.Prefix]uint16{}}
	var used4, used6 [129]bool
	for _, e := range l.Entry {
		code := e.GetCode()
		if !isCountry(code) {
			continue
		}
		idx := uint16(len(db.codes))
		db.codes = append(db.codes, code)
		for _, c := range e.GetCidr() {
			a, ok := netip.AddrFromSlice(c.GetIp())
			if !ok {
				continue
			}
			p, err := a.Prefix(int(c.GetPrefix()))
			if err != nil {
				continue
			}
			if _, dup := db.m[p]; !dup {
				db.m[p] = idx
			}
			if a.Is4() {
				used4[p.Bits()] = true
			} else {
				used6[p.Bits()] = true
			}
		}
	}
	for n := 128; n >= 0; n-- {
		if used4[n] {
			db.lens4 = append(db.lens4, n)
		}
		if used6[n] {
			db.lens6 = append(db.lens6, n)
		}
	}
	return db, nil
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
// unknown, private or not in the file. The longest matching prefix wins.
func (d *DB) Country(ip netip.Addr) string {
	if d == nil || !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	lens := d.lens6
	if ip.Is4() {
		lens = d.lens4
	}
	for _, n := range lens {
		p, err := ip.Prefix(n)
		if err != nil {
			continue
		}
		if i, ok := d.m[p]; ok {
			return d.codes[i]
		}
	}
	return ""
}

// Lazy returns a lookup that loads path on the first call, once. A file that
// cannot be read gives "" for every address.
func Lazy(path string) func(netip.Addr) string {
	var (
		once sync.Once
		db   *DB
	)
	return func(ip netip.Addr) string {
		once.Do(func() { db, _ = Load(path) })
		return db.Country(ip)
	}
}
