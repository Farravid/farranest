package own

import "testing"

func TestMayStop(t *testing.T) {
	cts := []Container{
		{ID: "hub", MachineID: 1, Name: "farranest", Self: true, NetworkMode: "container:vpn"},
		{ID: "vpn", MachineID: 1, Name: "vpn", NetworkMode: "container:base"},
		{ID: "base", MachineID: 1, Name: "base"},
		{ID: "other", MachineID: 1, Name: "other", NetworkMode: "container:vpn"},
		{ID: "vpn2", MachineID: 2, Name: "vpn"},
	}
	for _, c := range []struct {
		container string
		machine   int64
		unit      string
		want      bool
	}{
		{"hub", 0, "", true}, {"vpn", 0, "", true}, {"base", 0, "", true}, {"gone", 0, "", true},
		{"other", 0, "", false}, {"vpn2", 0, "", false},
		{"", 1, "docker.service", true}, {"", 2, "docker.service", false},
		{"", 2, "farranest-agent.service", true}, {"", 1, "nginx.service", false}, {"", 1, "", false},
	} {
		if got := MayStop(cts, c.container, c.machine, c.unit); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if !MayStop(cts[3:], "", 2, "docker.service") {
		t.Error("nobody knows where Farranest runs")
	}
}
