package main

import (
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
)

// markable is what the hands off marks need to know about the containers.
func markable(cs []fleet.ContainerView) []handsoff.Container {
	out := make([]handsoff.Container, 0, len(cs))
	for _, c := range cs {
		h := handsoff.Container{ID: c.ID, MachineID: c.MachineID, Name: c.Name, NetworkMode: c.NetworkMode, Local: c.Local}
		if c.ComposeProject != nil {
			h.Project = *c.ComposeProject
		}
		if c.ComposeService != nil {
			h.Service = *c.ComposeService
		}
		if c.ServiceID != nil {
			h.ServiceID = *c.ServiceID
		}
		if c.MonitorID != nil {
			h.MonitorID = *c.MonitorID
		}
		out = append(out, h)
	}
	return out
}
