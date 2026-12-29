package oui

import (
	"fmt"
	"testing"
)

func TestLookupRealPrefixes(t *testing.T) {
	cases := map[string]string{
		"b8:27:eb:12:34:56": "Raspberry Pi Foundation",
		"DC-A6-32-00-00-01": "Raspberry Pi Trading Ltd",
		"f0:9f:c2:aa:bb:cc": "Ubiquiti Inc",
		"34:31:c4:01:02:03": "AVM GmbH",
		"80:86:f2:00:11:22": "Intel Corporate",
		"00:03:93:00:00:00": "Apple, Inc.",
		"0003.9300.0001":    "Apple, Inc.",
	}
	for mac, want := range cases {
		if got, ok := Lookup(mac); !ok || got != want {
			t.Errorf("%s: got %q %v, want %q", mac, got, ok, want)
		}
	}
}

// 00:55:DA is an MA-L block of the IEEE itself, split into MA-M assignments;
// 00:1B:C5 is split into MA-S. The longest registered prefix must win.
func TestLongestPrefixWins(t *testing.T) {
	if v, _ := Lookup("00:55:da:00:00:01"); v != "Shinko Technos co.,ltd." {
		t.Errorf("MA-M: %q", v)
	}
	if v, _ := Lookup("00:55:da:10:00:01"); v != "KoolPOS Inc." {
		t.Errorf("MA-M: %q", v)
	}
	if v, _ := Lookup("00:1b:c5:00:10:23"); v != "OpenRB.com, Direct SIA" {
		t.Errorf("MA-S: %q", v)
	}
	if v, _ := Lookup("00:1b:c5:00:00:23"); v != "Converging Systems Inc." {
		t.Errorf("MA-S: %q", v)
	}
}

func TestRandomAndMalformed(t *testing.T) {
	if !Random("da:a1:19:00:00:01") || !Random("02:00:00:00:00:00") {
		t.Error("locally administered bit not detected")
	}
	if Random("b8:27:eb:12:34:56") {
		t.Error("global MAC marked random")
	}
	if _, ok := Lookup("da:a1:19:00:00:01"); ok {
		t.Error("random MAC must have no vendor")
	}
	for _, bad := range []string{"", "zz:zz:zz:zz:zz:zz", "b8:27:eb", "b8:27:eb:12:34:56:78"} {
		if _, ok := Lookup(bad); ok || Random(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if Len() < 50000 {
		t.Errorf("only %d prefixes loaded", Len())
	}
}

// Keeps the promise in docs/architecture/network-scanner.md: the table stays a few MB.
func TestMemory(t *testing.T) {
	Len()
	size := len(text)
	for _, l := range index {
		size += cap(l) * 16
	}
	if size > 4<<20 {
		t.Errorf("OUI table uses %d bytes", size)
	}
	t.Logf("OUI table: %.1f MB", float64(size)/(1<<20))
}

// A block the IEEE keeps for itself, or whose owner did not want to be listed,
// names no vendor.
func TestNoVendorName(t *testing.T) {
	for _, mac := range []string{"8c:1f:64:ff:70:01", "00:50:c2:ff:f0:01"} {
		if v, ok := Lookup(mac); ok {
			t.Errorf("%s: %q", mac, v)
		}
	}
	once.Do(load)
	private := 0
	for i, l := range index {
		for _, e := range l {
			if string(text[e.start:e.end]) != "Private" {
				continue
			}
			private++
			if v, ok := Lookup(fmt.Sprintf("%012x", e.prefix<<(48-bitsFor[i]))); ok && v == "Private" {
				t.Fatalf("%x: %q", e.prefix, v)
			}
		}
	}
	if private == 0 {
		t.Error("no private block in the table: this test checks nothing")
	}
}
