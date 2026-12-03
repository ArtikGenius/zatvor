package ipcountry

import (
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

func cidr(t *testing.T, s string) *geodata.CIDR {
	t.Helper()
	p := netip.MustParsePrefix(s)
	return &geodata.CIDR{Ip: p.Addr().AsSlice(), Prefix: uint32(p.Bits())}
}

func writeGeoIP(t *testing.T) string {
	t.Helper()
	l := &geodata.GeoIPList{Entry: []*geodata.GeoIP{
		{Code: "NL", Cidr: []*geodata.CIDR{cidr(t, "185.12.40.0/24")}},
		{Code: "RU", Cidr: []*geodata.CIDR{cidr(t, "5.8.0.0/16")}},
		{Code: "PRIVATE", Cidr: []*geodata.CIDR{cidr(t, "10.0.0.0/8")}},
	}}
	b, err := proto.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "geoip.dat")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCountry(t *testing.T) {
	db, err := Load(writeGeoIP(t))
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{
		"185.12.40.17": "NL",
		"5.8.1.1":      "RU",
		"10.1.1.1":     "",
		"2001:db8::1":  "",
		"8.8.8.8":      "",
	} {
		if got := db.Country(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Country(%s) = %q, want %q", ip, got, want)
		}
	}
	if got := db.Country(netip.Addr{}); got != "" {
		t.Errorf("invalid addr = %q", got)
	}
}

func TestLoadMissing(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "none.dat")); err == nil {
		t.Fatal("want an error")
	}
}

func writeList(t *testing.T, entries []*geodata.GeoIP) string {
	t.Helper()
	b, err := proto.Marshal(&geodata.GeoIPList{Entry: entries})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "geoip.dat")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The longest matching prefix wins, in both families, whatever the order of
// the entries; the gaps around a nested prefix still belong to the outer one.
func TestLongestPrefixWins(t *testing.T) {
	db, err := Load(writeList(t, []*geodata.GeoIP{
		{Code: "RU", Cidr: []*geodata.CIDR{cidr(t, "5.8.0.0/16"), cidr(t, "2001:db8::/32")}},
		{Code: "NL", Cidr: []*geodata.CIDR{cidr(t, "5.8.40.0/24"), cidr(t, "2001:db8:1::/48")}},
		{Code: "DE", Cidr: []*geodata.CIDR{cidr(t, "5.8.40.128/25"), cidr(t, "5.8.0.0/16")}}, // dup of the RU /16: the first entry keeps it
	}))
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{
		"5.7.255.255":     "",
		"5.8.0.0":         "RU",
		"5.8.39.255":      "RU",
		"5.8.40.0":        "NL",
		"5.8.40.127":      "NL",
		"5.8.40.128":      "DE",
		"5.8.40.255":      "DE",
		"5.8.41.0":        "RU",
		"5.8.255.255":     "RU",
		"5.9.0.0":         "",
		"2001:db8::1":     "RU",
		"2001:db8:1::1":   "NL",
		"2001:db8:2::1":   "RU",
		"2001:db9::":      "",
		"::ffff:5.8.40.1": "NL", // an IPv4-mapped address is an IPv4 address
	} {
		if got := db.Country(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Country(%s) = %q, want %q", ip, got, want)
		}
	}
}

// Prefixes that touch and share a country become one range, and the edges of
// the address space do not overflow.
func TestAdjacentMergeAndEdges(t *testing.T) {
	db, err := Load(writeList(t, []*geodata.GeoIP{
		{Code: "AA", Cidr: []*geodata.CIDR{cidr(t, "10.0.0.0/25"), cidr(t, "10.0.0.128/25"), cidr(t, "255.255.255.0/24"), cidr(t, "0.0.0.0/24")}},
		{Code: "BB", Cidr: []*geodata.CIDR{cidr(t, "ffff:ffff:ffff:ffff::/64"), cidr(t, "::/64")}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(db.v4.start); n > 7 {
		t.Errorf("%d IPv4 segments, want the two touching /25s merged (7 at most with the gaps)", n)
	}
	for ip, want := range map[string]string{
		"10.0.0.127": "AA", "10.0.0.128": "AA", "10.0.0.255": "AA", "10.0.1.0": "",
		"0.0.0.0": "AA", "255.255.255.255": "AA", "255.255.254.255": "",
		"::1": "BB", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff": "BB", "8000::": "",
	} {
		if got := db.Country(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Country(%s) = %q, want %q", ip, got, want)
		}
	}
}

// A synthetic file the size of the real one (about 1.4 M prefixes, in runs
// that merge, as real allocations do) must leave a table of a few MB: zatvord
// has 60 MB for everything (spec section 12).
func TestRetainedMemoryIsSmall(t *testing.T) {
	var v4, v6 []*geodata.CIDR
	for i := 0; i < 1_200_000; i++ {
		// /24 blocks, two of every three in use, so runs merge and gaps stay
		a := netip.AddrFrom4([4]byte{byte(1 + i>>16&0x7f), byte(i >> 8), byte(i), 0})
		if i%3 == 2 {
			continue
		}
		v4 = append(v4, &geodata.CIDR{Ip: a.AsSlice(), Prefix: 24})
	}
	for i := 0; i < 200_000; i++ {
		a := netip.AddrFrom16([16]byte{0x20, 0x01, byte(i >> 16), byte(i >> 8), byte(i), 0})
		v6 = append(v6, &geodata.CIDR{Ip: a.AsSlice(), Prefix: 48})
	}
	path := writeList(t, []*geodata.GeoIP{{Code: "AA", Cidr: v4[:len(v4)/2]}, {Code: "BB", Cidr: v4[len(v4)/2:]}, {Code: "CC", Cidr: v6}})
	v4, v6 = nil, nil

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	db, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	kept := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("retained %.1f MB; peak allocation during Load %.1f MB", float64(kept)/1e6, float64(after.TotalAlloc-before.TotalAlloc)/1e6)
	if kept > 16<<20 {
		t.Errorf("Load keeps %d MB, want at most 16", kept>>20)
	}
	if got := db.Country(netip.MustParseAddr("1.0.0.7")); got != "AA" {
		t.Errorf("Country(1.0.0.7) = %q", got)
	}
	runtime.KeepAlive(db)
}

// The real bundled file, when this checkout has it: a country is found and
// the retained table is far below the 60 MB budget.
func TestRealFile(t *testing.T) {
	path := filepath.Join("..", "..", "..", "third_party", "geo", "files", "v2fly-geoip.dat")
	if _, err := os.Stat(path); err != nil {
		t.Skip("no bundled geoip file in this checkout")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	db, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&after)
	kept := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("real file: load %s, retained %.1f MB, allocated %.0f MB, %d IPv4 and %d IPv6 ranges", took, float64(kept)/1e6, float64(after.TotalAlloc-before.TotalAlloc)/1e6, len(db.v4.start), len(db.v6.start))
	if kept > 16<<20 {
		t.Errorf("retained %d MB, want at most 16", kept>>20)
	}
	if got := db.Country(netip.MustParseAddr("77.88.8.8")); got != "RU" {
		t.Errorf("Country(77.88.8.8) = %q, want RU", got)
	}
	runtime.KeepAlive(db)
}

func TestDeferredAnswersAfterLoad(t *testing.T) {
	path := writeGeoIP(t)
	lookup, load := Deferred(path)
	ip := netip.MustParseAddr("185.12.40.17")
	if got := lookup(ip); got != "" {
		t.Fatalf("before load: %q, want empty (a lookup never loads)", got)
	}
	load()
	load() // once
	if got := lookup(ip); got != "NL" {
		t.Fatalf("after load: %q, want NL", got)
	}
	l2, load2 := Deferred(filepath.Join(t.TempDir(), "none.dat"))
	load2()
	if got := l2(ip); got != "" {
		t.Fatalf("unreadable file: %q, want empty", got)
	}
}

func BenchmarkLoadSynthetic(b *testing.B) {
	var cs []*geodata.CIDR
	for i := 0; i < 300_000; i++ {
		a := netip.AddrFrom4([4]byte{byte(1 + i>>16&0x7f), byte(i >> 8), byte(i), 0})
		cs = append(cs, &geodata.CIDR{Ip: a.AsSlice(), Prefix: 24})
	}
	raw, _ := proto.Marshal(&geodata.GeoIPList{Entry: []*geodata.GeoIP{{Code: "AA", Cidr: cs}}})
	path := filepath.Join(b.TempDir(), "g.dat")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Load(path); err != nil {
			b.Fatal(err)
		}
	}
}
