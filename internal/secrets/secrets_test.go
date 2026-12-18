package secrets

import "testing"

func TestRoundTrip(t *testing.T) {
	var k [32]byte
	k[0] = 7
	b, _ := New(k)
	s, err := b.Seal("tk_secret")
	if err != nil || s == "" || s == "tk_secret" {
		t.Fatalf("seal: %q %v", s, err)
	}
	p, err := b.Open(s)
	if err != nil || p != "tk_secret" {
		t.Fatalf("open: %q %v", p, err)
	}
	if e, _ := b.Seal(""); e != "" {
		t.Fatal("empty value must stay empty")
	}
	var other [32]byte
	b2, _ := New(other)
	if _, err := b2.Open(s); err == nil {
		t.Fatal("wrong key must fail")
	}
}
