package geodns

import (
	"net/netip"
	"testing"
)

func TestTableLocates(t *testing.T) {
	var b Builder
	add := func(from, to string, lat, lon float64) {
		if err := b.Add(netip.MustParseAddr(from), netip.MustParseAddr(to), Location{lat, lon}); err != nil {
			t.Fatal(err)
		}
	}
	add("1.0.0.0", "1.0.0.255", 23.8, 90.4)
	add("1.0.1.0", "1.0.1.255", 23.9, 90.3) // same cell: one entry
	add("2.0.0.0", "2.0.0.255", -23.5, -46.6)
	add("2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", 50.1, 8.7)
	raw := b.Table().Marshal()
	table, err := ParseTable(raw)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]Location{
		"1.0.0.7": {24, 90}, "1.0.1.255": {24, 90}, "2.0.0.1": {-24, -46}, "2001:db8::1": {50, 8},
	} {
		got, ok := table.Locate(netip.MustParseAddr(addr))
		if !ok || got != want {
			t.Errorf("%s: %v %v, want %v", addr, got, ok, want)
		}
	}
	// Before, between and after the ranges is unknown.
	for _, addr := range []string{"0.0.0.1", "1.0.2.0", "3.0.0.0", "2001:db7::1", "2001:db9::1"} {
		if got, ok := table.Locate(netip.MustParseAddr(addr)); ok {
			t.Errorf("%s: %v, want unknown", addr, got)
		}
	}
	if n := table.Entries(); n != 6 {
		t.Errorf("entries %d, want 6 (ranges and the gaps after them, merged)", n)
	}
	if _, err := ParseTable(raw[:len(raw)-3]); err == nil {
		t.Error("a cut-off table parsed")
	}
}
