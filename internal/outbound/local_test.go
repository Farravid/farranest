package outbound

import "testing"

func TestIsLocal(t *testing.T) {
	for host, want := range map[string]bool{
		"192.168.1.20": true, "10.0.0.5": true, "127.0.0.1": true, "[::1]": true, "fe80::1": true,
		"ollama": true, "torre.lan": true, "nas.local": true, "pc.home.arpa": true,
		"8.8.8.8": false, "2001:4860:4860::8888": false, "": false,
	} {
		if got := IsLocal(host); got != want {
			t.Errorf("IsLocal(%q) = %v, want %v", host, got, want)
		}
	}
}
