package proxmox

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StartPrivilege is the only privilege beyond reading a token may have: a
// person who adds it lets Farranest start a stopped guest. Proxmox has no
// narrower one, so Farranest itself never asks for anything but start.
const StartPrivilege = "VM.PowerMgmt"

// ErrCannotStart: the token was not given StartPrivilege.
var ErrCannotStart = errors.New("the Proxmox token only reads: add " + StartPrivilege + " to it to let Farranest start guests")

// starter is the one change Farranest makes in Proxmox. The demo's source
// does not have it.
type starter interface {
	Start(ctx context.Context, node, ref string) error
}

// Start is POST /nodes/{node}/{qemu|lxc}/{vmid}/status/start: it asks for
// the start and does not wait for it.
func (c *Client) Start(ctx context.Context, node, ref string) error {
	return c.do(ctx, "POST", "/nodes/"+node+"/"+ref+"/status/start", nil)
}

// StartRefused is why a guest is not started, in words for a person.
type StartRefused struct{ Msg string }

func (e *StartRefused) Error() string { return e.Msg }

// StartGuest starts a guest that is stopped and must always run, and nothing
// else. It reads the cluster again first: the last read may be 30 s old.
func (s *Service) StartGuest(ctx context.Context, ref string) (string, error) {
	c := s.Settings.Get().Proxmox
	s.mu.Lock()
	state, can := s.inv.State, s.canStart
	s.mu.Unlock()
	if !c.Enabled || state != "ok" && state != "insufficient" {
		return "", &StartRefused{"The Proxmox connection does not work"}
	}
	src, err := s.open(c)
	if err != nil {
		return "", err
	}
	st, ok := src.(starter)
	if !ok || !can {
		return "", ErrCannotStart
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := src.Resources(ctx)
	if err != nil {
		return "", err
	}
	var g *Resource
	online := map[string]bool{}
	for i, r := range res {
		if r.Type == "node" {
			online[r.Node] = r.Status == "online"
		} else if (r.Type == "qemu" || r.Type == "lxc") && r.Type+"/"+strconv.Itoa(r.VMID) == ref {
			g = &res[i]
		}
	}
	if g == nil || bool(g.Template) {
		return "", &StartRefused{"Proxmox has no such guest"}
	}
	name := g.Name
	if name == "" {
		name = ref
	}
	switch {
	case g.Status != "stopped":
		return name, &StartRefused{fmt.Sprintf("%s is not stopped: Proxmox says %s", name, g.Status)}
	case g.Lock != "":
		return name, &StartRefused{fmt.Sprintf("Proxmox holds %s (lock: %s)", name, g.Lock)}
	case g.HAState != "" && g.HAState != "unmanaged":
		return name, &StartRefused{fmt.Sprintf("%s is managed by Proxmox's high availability, which decides whether it runs", name)}
	case !online[g.Node]:
		return name, &StartRefused{fmt.Sprintf("Node %s does not answer", g.Node)}
	case s.offIsNormal(s.guest(ref)):
		return name, &StartRefused{fmt.Sprintf("%s is marked as stopped now and then", name)}
	}
	if err := st.Start(ctx, g.Node, ref); err != nil {
		return name, err
	}
	s.Trigger()
	return name, nil
}

// guest is the guest as last read; only its ref when it is not there.
func (s *Service) guest(ref string) Guest {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.inv.Guests {
		if g.Ref == ref {
			return g
		}
	}
	return Guest{Ref: ref}
}

// mayStart: the token has StartPrivilege on some guest. Proxmox itself says no
// for the others.
func mayStart(perms map[string]map[string]Flag) bool {
	for path, privs := range perms {
		if (path == "/" || path == "/vms" || strings.HasPrefix(path, "/vms/") || strings.HasPrefix(path, "/pool/")) && bool(privs[StartPrivilege]) {
			return true
		}
	}
	return false
}
