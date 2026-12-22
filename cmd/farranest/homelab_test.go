package main

import (
	"reflect"
	"testing"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/proxmox"
)

func TestMachineRefsCarryEverythingTheLinkUses(t *testing.T) {
	macs, contested := []string{"bc:24:11:00:00:01"}, []string{"bc:24:11:00:00:02"}
	got := machineRefs([]fleet.NamedMachine{{ID: 7, Name: "web", Hostname: "web.home.arpa", MonitorID: 3, Power: "intermittent", PowerSet: true, MACs: macs, ContestedMACs: contested}})
	want := []proxmox.MachineRef{{ID: 7, Name: "web", Hostname: "web.home.arpa", MonitorID: 3, Power: "intermittent", PowerSet: true, MACs: macs, ContestedMACs: contested}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
