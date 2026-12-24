// Package own knows what Farranest runs on, so that nothing it does by itself
// stops it.
package own

import "strings"

// Container is what must be known of each container. NetworkMode is
// "container:<name>" on another one's network.
type Container struct {
	ID          string
	Name        string
	MachineID   int64
	NetworkMode string
	Self        bool // part of Farranest
}

// MayStop says whether stopping or restarting a container or a systemd
// unit may stop Farranest: it is part of it (its containers carry the
// farranest.self label), gives it its network, directly or through others, or is
// the Docker it runs in. Also when it can't be told: a container that is not in
// the list, or a Docker when Farranest is not in it. An empty container and an
// empty unit are nothing to stop.
func MayStop(cts []Container, container string, machine int64, unit string) bool {
	if container != "" {
		listed := false
		for _, c := range cts {
			listed = listed || c.ID == container
		}
		return !listed || needed(cts)[container]
	}
	if strings.HasPrefix(unit, "farranest") {
		return true
	}
	switch name, _, _ := strings.Cut(unit, "."); name {
	case "docker", "containerd", "podman":
	default:
		return false
	}
	listed := false
	for _, c := range cts {
		if c.Self && c.MachineID == machine {
			return true
		}
		listed = listed || c.Self
	}
	return !listed
}

// needed are the containers Farranest needs to run: its own, those whose
// network they use, those whose network these use, and so on.
func needed(cts []Container) map[string]bool {
	needs := map[string]bool{}
	var add func(Container)
	add = func(c Container) {
		if needs[c.ID] {
			return
		}
		needs[c.ID] = true
		for _, o := range cts {
			if o.MachineID == c.MachineID && c.NetworkMode == "container:"+o.Name {
				add(o)
			}
		}
	}
	for _, c := range cts {
		if c.Self {
			add(c)
		}
	}
	return needs
}
