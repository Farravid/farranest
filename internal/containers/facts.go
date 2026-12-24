package containers

import (
	"context"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
)

// Phase 7: facts for the homelab map (networks, network mode, internal ports
// and environment variables that name another host).

type netCache struct {
	at   time.Time
	byID map[string]dockerapi.Network
}

// networks returns Docker's networks by id, cached for a minute. A proxy
// that refuses /networks (NETWORKS=0) leaves driver and subnet empty.
func (c *Collector) networks(ctx context.Context) map[string]dockerapi.Network {
	c.mu.Lock()
	nc := c.nets
	c.mu.Unlock()
	// A refusal (proxy without NETWORKS=1) is cached too, so it isn't asked every poll.
	if !nc.at.IsZero() && time.Since(nc.at) < time.Minute {
		return nc.byID
	}
	list, _ := c.Client.Networks(ctx)
	byID := map[string]dockerapi.Network{}
	for _, n := range list {
		byID[n.ID] = n
	}
	c.mu.Lock()
	c.nets = netCache{at: time.Now(), byID: byID}
	c.mu.Unlock()
	return byID
}

// ApplyFacts copies the map's facts from `docker inspect`. names maps
// container ids (full or short) to names, to resolve "container:<id>".
func ApplyFacts(ct *agentproto.Container, in *dockerapi.Inspect, nets map[string]dockerapi.Network, names map[string]string) {
	ct.NetworkMode = ResolveNetworkMode(in.HostConfig.NetworkMode, names)
	for p := range in.Config.ExposedPorts {
		ct.ExposedPorts = append(ct.ExposedPorts, p)
	}
	sort.Strings(ct.ExposedPorts)
	ct.EnvHints = EnvHints(in.Config.Env)
	ct.Created = in.Created
	for _, h := range in.HostConfig.ExtraHosts {
		if i := strings.IndexAny(h, ":="); i > 0 {
			ct.ExtraHosts = append(ct.ExtraHosts, h[:i])
		}
	}
	var list []agentproto.ContainerNet
	for name, ep := range in.NetworkSettings.Networks {
		if name == "host" || name == "none" || strings.HasPrefix(ct.NetworkMode, "container:") {
			continue
		}
		cn := agentproto.ContainerNet{Name: name, IP: ep.IPAddress, Gateway: ep.Gateway}
		if n, ok := nets[ep.NetworkID]; ok {
			cn.Driver = n.Driver
			if len(n.IPAM.Config) > 0 {
				cn.Subnet = n.IPAM.Config[0].Subnet
			}
		}
		if cn.Subnet == "" && ep.IPAddress != "" && ep.IPPrefixLen > 0 {
			if _, ipn, err := net.ParseCIDR(ep.IPAddress + "/" + strconv.Itoa(ep.IPPrefixLen)); err == nil {
				cn.Subnet = ipn.String()
			}
		}
		seen := map[string]bool{ct.Name: true}
		for _, a := range append(append([]string{}, ep.Aliases...), ep.DNSNames...) {
			// Docker adds the short id as an alias; it says nothing to a person.
			if seen[a] || strings.HasPrefix(ct.ID, a) || strings.HasPrefix(a, ct.ID) {
				continue
			}
			seen[a] = true
			cn.Aliases = append(cn.Aliases, a)
		}
		list = append(list, cn)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	ct.Networks = list
}

// ResolveNetworkMode turns "container:<id>" into "container:<name>".
func ResolveNetworkMode(mode string, names map[string]string) string {
	ref, ok := strings.CutPrefix(mode, "container:")
	if !ok {
		return mode
	}
	if n, ok := names[ref]; ok {
		return "container:" + n
	}
	for id, n := range names {
		if len(ref) >= 12 && strings.HasPrefix(id, ref) || len(id) >= 12 && strings.HasPrefix(ref, id) {
			return "container:" + n
		}
	}
	return mode
}

const maxHints = 20

var (
	// KEY, ACCESS, USER and LOGIN: S3_ACCESS_KEY=AKIA… or DB_USER=immich would
	// otherwise pass as a "host" (any bare word does).
	secretKey = regexp.MustCompile(`(?i)PASS|SECRET|TOKEN|PRIVATE|CREDENTIAL|SALT|AUTH|KEY|ACCESS|USER|LOGIN|COOKIE|SESSION`)
	hostKey   = regexp.MustCompile(`(?i)HOST|URL|URI|ADDR|SERVER|ENDPOINT|UPSTREAM|BACKEND|BROKER|REDIS|DB|DATABASE|POSTGRES|MYSQL|MARIADB|MONGO|AMQP|MQTT|S3|PROXY|SMTP`)
	hostName  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]*[A-Za-z0-9])?$`)
)

// EnvHints keeps the variables that name another host or service, reduced to
// scheme://host:port. It runs on the container's own machine: keys that look
// secret are dropped and user, password, path and query never leave it.
func EnvHints(env []string) []agentproto.EnvHint {
	var out []agentproto.EnvHint
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || secretKey.MatchString(k) || !hostKey.MatchString(k) {
			continue
		}
		if h := hostValue(strings.TrimSpace(v)); h != "" {
			out = append(out, agentproto.EnvHint{Key: k, Value: h})
		}
		if len(out) == maxHints {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// hostValue reduces v to scheme://host:port, host:port or host, or "" when it
// isn't one.
func hostValue(v string) string {
	if v == "" || strings.ContainsAny(v, " \t,;") {
		return ""
	}
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil || u.Hostname() == "" || !hostLike(u.Hostname()) {
			return ""
		}
		return strings.ToLower(u.Scheme) + "://" + u.Host
	}
	if strings.ContainsAny(v, "/@?") {
		return ""
	}
	host, port, err := net.SplitHostPort(v)
	if err == nil {
		if _, perr := strconv.Atoi(port); perr != nil || !hostLike(host) {
			return ""
		}
		return v
	}
	if !hostLike(v) {
		return ""
	}
	return v
}

func hostLike(h string) bool {
	if net.ParseIP(h) != nil {
		return true
	}
	if !hostName.MatchString(h) {
		return false
	}
	if _, err := strconv.ParseFloat(h, 64); err == nil {
		return false
	}
	switch strings.ToLower(h) {
	case "true", "false", "yes", "no", "on", "off", "none", "null", "disabled", "enabled":
		return false
	}
	// A name with letters: "immich-postgres", "db", "mosquitto", "nas.home.arpa".
	return strings.ContainsAny(strings.ToLower(h), "abcdefghijklmnopqrstuvwxyz")
}
