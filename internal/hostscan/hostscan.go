// Package hostscan lists the systemd services that listen on a TCP port. It
// runs on the host as root from a systemd timer (`farranest hostscan`) and writes a
// JSON file that the unprivileged farranest container reads; the container itself
// never gets host /proc, D-Bus or extra capabilities.
package hostscan

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Port struct {
	Port    int    `json:"port"`
	Address string `json:"address"`
	Proto   string `json:"proto"`
}

type Unit struct {
	Unit        string `json:"unit"`
	Description string `json:"description,omitempty"`
	PID         int    `json:"pid"`
	Ports       []Port `json:"ports"`
}

type Report struct {
	GeneratedAt time.Time `json:"generatedAt"`
	Host        string    `json:"host"`
	Units       []Unit    `json:"units"`
}

// Processes that belong to Docker (published ports): Docker discovery covers them.
var skipComm = map[string]bool{"docker-proxy": true, "dockerd": true, "containerd": true, "containerd-shim": true, "containerd-shim-runc-v2": true}

// ParseProcNetTCP returns listening sockets (state 0A) as inode → address:port.
func ParseProcNetTCP(r *bufio.Scanner, v6 bool) map[string]Port {
	return parseProcNet(r, v6, "tcp")
}

// ParseProcNetUDP returns the UDP sockets that take datagrams from anyone
// (bound, and not connected to one peer).
func ParseProcNetUDP(r *bufio.Scanner, v6 bool) map[string]Port {
	return parseProcNet(r, v6, "udp")
}

func parseProcNet(r *bufio.Scanner, v6 bool, proto string) map[string]Port {
	out := map[string]Port{}
	first := true
	for r.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(r.Text())
		if len(f) < 10 || proto == "tcp" && f[3] != "0A" || proto == "udp" && (f[3] != "07" || !strings.HasSuffix(f[2], ":0000")) {
			continue
		}
		hostHex, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			continue
		}
		out[f[9]] = Port{Port: int(port), Address: decodeAddr(hostHex, v6), Proto: proto}
	}
	return out
}

// decodeAddr reads /proc/net/tcp's little-endian 32-bit words.
func decodeAddr(h string, v6 bool) string {
	b, err := hex.DecodeString(h)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return h
	}
	for i := 0; i+4 <= len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	return net.IP(b).String()
}

// UnitFromCgroup extracts "foo.service" from /proc/<pid>/cgroup, or "" for
// containers, user sessions and scopes.
func UnitFromCgroup(cg string) string {
	for _, line := range strings.Split(cg, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		p := parts[2]
		if strings.Contains(p, "docker") || strings.Contains(p, "containerd") || strings.Contains(p, "libpod") || strings.Contains(p, "/user.slice/") {
			return ""
		}
		segs := strings.Split(p, "/")
		for i := len(segs) - 1; i >= 0; i-- {
			if strings.HasSuffix(segs[i], ".service") {
				return segs[i]
			}
		}
	}
	return ""
}

func unitDescription(unit string) string {
	for _, dir := range []string{"/etc/systemd/system", "/run/systemd/system", "/lib/systemd/system", "/usr/lib/systemd/system"} {
		f, err := os.Open(filepath.Join(dir, unit))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "Description="); ok {
				f.Close()
				return strings.TrimSpace(v)
			}
		}
		f.Close()
	}
	return ""
}

// Scan reads procRoot (normally /proc) and groups listening sockets by unit.
func Scan(procRoot string) (Report, error) {
	sockets := map[string]Port{}
	for _, name := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(procRoot, "net", name))
		if err != nil {
			continue
		}
		for k, v := range ParseProcNetTCP(bufio.NewScanner(f), name == "tcp6") {
			sockets[k] = v
		}
		f.Close()
	}
	if len(sockets) == 0 {
		return Report{}, fmt.Errorf("no listening sockets found in %s/net", procRoot)
	}
	byUnit := map[string]*Unit{}
	entries, _ := os.ReadDir(procRoot)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(procRoot, e.Name())
		comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
		if skipComm[strings.TrimSpace(string(comm))] {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		var mine []Port
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			if p, ok := sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")]; ok {
				mine = append(mine, p)
			}
		}
		if len(mine) == 0 {
			continue
		}
		cg, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
		unit := UnitFromCgroup(string(cg))
		if unit == "" {
			continue
		}
		u := byUnit[unit]
		if u == nil {
			u = &Unit{Unit: unit, PID: pid, Description: unitDescription(unit)}
			byUnit[unit] = u
		}
		for _, p := range mine {
			dup := false
			for _, q := range u.Ports {
				dup = dup || (q.Port == p.Port && q.Address == p.Address)
			}
			if !dup {
				u.Ports = append(u.Ports, p)
			}
		}
	}
	host, _ := os.Hostname()
	rep := Report{GeneratedAt: time.Now().UTC(), Host: host, Units: []Unit{}}
	for _, u := range byUnit {
		sort.Slice(u.Ports, func(i, j int) bool { return u.Ports[i].Port < u.Ports[j].Port })
		rep.Units = append(rep.Units, *u)
	}
	sort.Slice(rep.Units, func(i, j int) bool { return rep.Units[i].Unit < rep.Units[j].Unit })
	return rep, nil
}

// WriteAtomic writes the report next to path and renames it into place,
// world-readable so the container's non-root user can read it.
func WriteAtomic(path string, rep Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hostscan-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Loopback reports whether every address of the port is loopback-only.
func (p Port) Loopback() bool {
	ip := net.ParseIP(p.Address)
	return ip != nil && ip.IsLoopback()
}
