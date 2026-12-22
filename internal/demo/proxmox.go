package demo

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/settings"
)

// ProxmoxDemo turns on a simulated Proxmox VE cluster: two nodes, a few VMs
// and containers (one is atlas, which also has an agent, found by its MAC
// address) and their storage.
func ProxmoxDemo(ctx context.Context, set *settings.Service, px *proxmox.Service) {
	if set.Get().Proxmox.URL == "" {
		secret, _ := set.Seal(settings.FieldProxmoxSecret, "00000000-0000-4000-8000-000000000000")
		set.Update(ctx, func(a *settings.All) error {
			a.Proxmox = settings.Proxmox{Enabled: true, URL: "https://pve.home.arpa:8006", TokenID: "farranest@pve!monitor", Secret: secret,
				Fingerprint: "3F:7A:1C:5E:92:0B:44:D8:6E:13:A9:B2:C7:58:0D:E4:71:2F:96:3A:C0:5B:8E:17:D4:29:6C:A3:F0:4E:B1:85"}
			return nil
		})
	}
	px.NewSource = func(settings.Proxmox, string) (proxmox.Source, error) { return demoPVE{}, nil }
}

type demoPVE struct{}

func (demoPVE) Version(context.Context) (proxmox.Version, error) {
	return proxmox.Version{Release: "9.1", Version: "9.1.2"}, nil
}

func (demoPVE) Permissions(context.Context, string) (map[string]map[string]proxmox.Flag, error) {
	audit := map[string]proxmox.Flag{"Datastore.Audit": true, "Mapping.Audit": true, "Pool.Audit": true, "SDN.Audit": true, "Sys.Audit": true, "VM.Audit": true}
	return map[string]map[string]proxmox.Flag{"/": audit, "/nodes": audit, "/vms": audit}, nil
}

// GuestMACs: the addresses demoAddrs gives atlas and tower; the rest, their own.
func (demoPVE) GuestMACs(_ context.Context, _, ref string) ([]string, error) {
	_, vmid, _ := strings.Cut(ref, "/")
	if mac := map[string]string{"101": "9c:6b:00:31:5a:10", "130": "04:42:1a:88:3d:20", "131": "04:42:1a:88:3d:20"}[vmid]; mac != "" {
		return []string{mac}, nil
	}
	n, _ := strconv.Atoi(vmid)
	return []string{fmt.Sprintf("bc:24:11:00:%02x:%02x", n>>8, n&255)}, nil
}

func (demoPVE) Resources(context.Context) ([]proxmox.Resource, error) {
	now := time.Now()
	wave := func(base, amp, period float64) float64 {
		return math.Max(0.002, base+amp*math.Sin(float64(now.Unix())/period))
	}
	up := func(d time.Duration) int64 { return int64(d.Seconds()) }
	day := 24 * time.Hour
	return []proxmox.Resource{
		{ID: "node/oak", Type: "node", Node: "oak", Status: "online", CPU: wave(0.18, 0.06, 300), MaxCPU: 16, Mem: 41 * gib, MaxMem: 64 * gib, Disk: 38 * gib, MaxDisk: 94 * gib, Uptime: up(23 * day)},
		{ID: "node/birch", Type: "node", Node: "birch", Status: "online", CPU: wave(0.07, 0.03, 420), MaxCPU: 8, Mem: 13 * gib, MaxMem: 32 * gib, Disk: 21 * gib, MaxDisk: 94 * gib, Uptime: up(23 * day)},

		{ID: "qemu/101", Type: "qemu", Node: "oak", VMID: 101, Name: "docker-prod", Status: "running", CPU: wave(0.22, 0.08, 240), MaxCPU: 8, Mem: 11 * gib, MaxMem: 16 * gib, Disk: 0, MaxDisk: 256 * gib, Uptime: up(12 * day), Tags: "docker;prod"},
		{ID: "qemu/102", Type: "qemu", Node: "oak", VMID: 102, Name: "home-assistant", Status: "running", CPU: wave(0.04, 0.02, 180), MaxCPU: 2, Mem: 3 * gib, MaxMem: 4 * gib, MaxDisk: 32 * gib, Uptime: up(23 * day), Tags: "home"},
		{ID: "lxc/200", Type: "lxc", Node: "oak", VMID: 200, Name: "adguard", Status: "running", CPU: wave(0.01, 0.005, 200), MaxCPU: 1, Mem: gib / 4, MaxMem: gib / 2, Disk: 2 * gib, MaxDisk: 8 * gib, Uptime: up(23 * day), Tags: "dns"},
		{ID: "lxc/201", Type: "lxc", Node: "birch", VMID: 201, Name: "caddy", Status: "running", CPU: wave(0.02, 0.01, 260), MaxCPU: 1, Mem: gib / 5, MaxMem: gib, Disk: 1 * gib, MaxDisk: 8 * gib, Uptime: up(9 * day), Tags: "web"},
		{ID: "lxc/202", Type: "lxc", Node: "birch", VMID: 202, Name: "paperless", Status: "running", CPU: wave(0.06, 0.04, 330), MaxCPU: 2, Mem: 2 * gib, MaxMem: 4 * gib, Disk: 14 * gib, MaxDisk: 32 * gib, Uptime: up(9 * day), Tags: "docs"},
		{ID: "qemu/110", Type: "qemu", Node: "birch", VMID: 110, Name: "win11-games", Status: "stopped", MaxCPU: 6, MaxMem: 16 * gib, MaxDisk: 200 * gib, Tags: "gpu"},
		{ID: "qemu/120", Type: "qemu", Node: "birch", VMID: 120, Name: "debian-lab", Status: "stopped", MaxCPU: 2, MaxMem: 4 * gib, MaxDisk: 32 * gib, Tags: "test"},
		// tower and a restored copy share the agent machine's MAC address: the demo shows the ambiguity notice.
		{ID: "qemu/130", Type: "qemu", Node: "birch", VMID: 130, Name: "tower", Status: "stopped", MaxCPU: 8, MaxMem: 32 * gib, MaxDisk: 500 * gib, Tags: "gpu"},
		{ID: "qemu/131", Type: "qemu", Node: "oak", VMID: 131, Name: "tower", Status: "stopped", MaxCPU: 8, MaxMem: 32 * gib, MaxDisk: 500 * gib, Tags: "copy"},
		{ID: "qemu/9000", Type: "qemu", Node: "oak", VMID: 9000, Name: "debian-13-template", Status: "stopped", MaxCPU: 2, MaxMem: 2 * gib, MaxDisk: 16 * gib, Template: true},

		{ID: "storage/oak/local", Type: "storage", Node: "oak", Storage: "local", PluginType: "dir", Status: "available", Disk: 38 * gib, MaxDisk: 94 * gib},
		{ID: "storage/oak/local-zfs", Type: "storage", Node: "oak", Storage: "local-zfs", PluginType: "zfspool", Status: "available", Disk: 612 * gib, MaxDisk: 1800 * gib},
		{ID: "storage/oak/pbs", Type: "storage", Node: "oak", Storage: "pbs", PluginType: "pbs", Status: "available", Disk: 2900 * gib, MaxDisk: 7300 * gib, Shared: true},
		{ID: "storage/birch/local", Type: "storage", Node: "birch", Storage: "local", PluginType: "dir", Status: "available", Disk: 21 * gib, MaxDisk: 94 * gib},
		{ID: "storage/birch/local-lvm", Type: "storage", Node: "birch", Storage: "local-lvm", PluginType: "lvmthin", Status: "available", Disk: 288 * gib, MaxDisk: 850 * gib},
		{ID: "storage/birch/pbs", Type: "storage", Node: "birch", Storage: "pbs", PluginType: "pbs", Status: "available", Disk: 2900 * gib, MaxDisk: 7300 * gib, Shared: true},
	}, nil
}
