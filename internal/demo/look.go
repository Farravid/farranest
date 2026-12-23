package demo

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// What the demo's machine and its Docker answer when Farranest looks inside.

func (h *host) Search(ctx context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	lines, err := h.Logs(ctx, q.Container, 300)
	return pick(lines, q), err
}

// pick keeps the newest lines that match.
func pick(lines []agentproto.LogLine, q agentproto.LookLogsArgs) agentproto.LookLogs {
	out := agentproto.LookLogs{Lines: []agentproto.LookLine{}}
	for _, l := range lines {
		if l.T >= q.Since && (q.Until == 0 || l.T <= q.Until) && strings.Contains(strings.ToLower(l.Line), strings.ToLower(q.Text)) {
			out.Lines = append(out.Lines, agentproto.LookLine{T: l.T, Stream: l.Stream, Unit: q.Unit, Line: l.Line})
		}
	}
	if n := len(out.Lines) - q.Lines; q.Lines > 0 && n > 0 {
		out.Lines, out.Truncated = out.Lines[n:], true
	}
	return out
}

func (h *host) Detail(ctx context.Context, name string) (*agentproto.LookContainer, error) {
	list, _ := h.Snapshot(ctx)
	for _, c := range list {
		if c.Name != name {
			continue
		}
		dir := "/srv/stacks/" + *c.ComposeProject
		return &agentproto.LookContainer{ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, ExitCode: c.ExitCode, StartedAt: *c.StartedAt, RestartCount: c.RestartCount,
			Restart: "unless-stopped", User: "1000:1000", NetworkMode: c.NetworkMode, EnvNames: []string{"PGID", "PUID", "TZ"}, EnvHints: c.EnvHints,
			Mounts: []agentproto.LookMount{{Type: "bind", HostPath: dir + "/config", Target: "/config", RW: true}}}, nil
	}
	return nil, errors.New("docker inspect: 404 no such container")
}

func (h *host) Declared(ctx context.Context, name string) (compose, mounts []string, err error) {
	d, err := h.Detail(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	config := d.Mounts[0].HostPath
	return []string{strings.TrimSuffix(config, "config") + "compose.yaml"}, []string{config}, nil
}

func (a *agent) look(name string, args any) (any, error) {
	b, _ := json.Marshal(args)
	now := time.Now()
	switch name {
	case "look.logs":
		var q agentproto.LookLogsArgs
		json.Unmarshal(b, &q)
		var lines []agentproto.LogLine
		for i := 120; i > 0; i-- {
			lines = append(lines, agentproto.LogLine{T: now.Add(-time.Duration(i) * 7 * time.Minute).UnixMilli(), Line: []string{"usb 2-1: reset high-speed USB device number 3", "Started Daily apt download activities", "EXT4-fs (sda1): re-mounted", "Reached target Timers"}[i%4]})
		}
		return pick(lines, q), nil
	case "look.processes":
		p := []agentproto.LookProcess{
			{PID: 2214, Name: "ollama", User: "ollama", State: "S", CPUPct: 38.5, MemBytes: 6 * gib, Command: "/usr/local/bin/ollama serve", Unit: "ollama.service"},
			{PID: 1408, Name: "smbd", User: "root", State: "S", CPUPct: 2.1, MemBytes: gib / 16, Command: "/usr/sbin/smbd --foreground", Unit: "smbd.service"}}
		return agentproto.LookProcesses{Total: 312, Cores: 16, MemBytes: 64 * gib, ByCPU: p, ByMemory: p}, nil
	case "look.disk":
		return agentproto.LookDisk{Filesystems: []agentproto.LookFilesystem{
			{Mount: "/", Device: "/dev/nvme0n1p2", Type: "ext4", State: "ok", TotalBytes: 460 * gib, UsedBytes: 210 * gib, FreeBytes: 227 * gib, Inodes: 30_531_584, InodesUsed: 1_204_331},
			{Mount: "/srv", Device: "/dev/sda1", Type: "ext4", State: "ok", TotalBytes: 3600 * gib, UsedBytes: 2100 * gib, FreeBytes: 1320 * gib, Inodes: 244_195_328, InodesUsed: 2_811_045}}}, nil
	case "look.usage":
		var q agentproto.LookUsageArgs
		json.Unmarshal(b, &q)
		return agentproto.LookUsage{Path: q.Path, Mount: "/", Bytes: 96 * gib, UsedBytes: 210 * gib, Folders: []agentproto.LookSize{
			{Path: strings.TrimSuffix(q.Path, "/") + "/photos", Bytes: 71 * gib}, {Path: strings.TrimSuffix(q.Path, "/") + "/documents", Bytes: 25 * gib}}}, nil
	case "look.units":
		var q agentproto.LookUnitsArgs
		json.Unmarshal(b, &q)
		var out agentproto.LookUnits
		for _, u := range a.units {
			if (q.State == "" || q.State == u.ActiveState) && (q.Type == "" || q.Type == "service") {
				out.Units = append(out.Units, agentproto.LookUnitRow{Name: u.Name, Description: u.Description, Load: "loaded", Active: u.ActiveState, Sub: u.SubState, Enabled: "enabled"})
			}
		}
		return out, nil
	case "look.unit":
		var q agentproto.LookUnitArgs
		json.Unmarshal(b, &q)
		for _, u := range a.units {
			if u.Name == q.Unit {
				return agentproto.LookUnit{LookUnitRow: agentproto.LookUnitRow{Name: u.Name, Description: u.Description, Load: "loaded", Active: u.ActiveState, Sub: u.SubState, Enabled: "enabled"},
					Properties: map[string]string{"Result": "success"}, Links: []agentproto.LookUnitLink{{Relation: "After", Name: "network.target", Load: "loaded", Active: "active"}},
					Files: []agentproto.LookFile{{Path: "/etc/systemd/system/" + u.Name, Kind: "unit", Content: "[Unit]\nDescription=" + u.Description + "\nAfter=network.target\n"}}}, nil
			}
		}
		return nil, errors.New("this machine has no unit called " + q.Unit)
	case "look.ports":
		var out agentproto.LookPorts
		for _, u := range a.units {
			for _, p := range u.Ports {
				out.Ports = append(out.Ports, agentproto.LookPort{Proto: "tcp", Address: "0.0.0.0", Port: p, PID: *u.MainPID, Process: strings.TrimSuffix(u.Name, ".service"), Unit: u.Name})
			}
		}
		return out, nil
	case "look.files", "look.file":
		var q agentproto.LookFilesArgs
		json.Unmarshal(b, &q)
		if len(q.Compose) == 0 || name == "look.file" && q.Path != q.Compose[0] {
			return nil, errors.New(q.Path + " is not among the files this app declares")
		}
		content := "services:\n  " + q.Container + ":\n    restart: unless-stopped\n    environment:\n      TZ: Etc/UTC\n"
		f := agentproto.LookFile{Path: q.Compose[0], Kind: "compose", Bytes: int64(len(content)), Modified: now.AddDate(0, -1, 0).UnixMilli()}
		if name == "look.files" {
			return agentproto.LookFiles{Files: []agentproto.LookFile{f}}, nil
		}
		f.Content = content
		return f, nil
	}
	return nil, errors.New("this machine does not report containers through the agent")
}
