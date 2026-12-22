package proxycheck

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// S13: the compose's prune proxy runs deploy/socket-proxy/prune.cfg, which
// allows only the two prunes, and no tecnativa variable opens anything else.
func TestComposePruneProxyOnlyPrunes(t *testing.T) {
	raw, err := os.ReadFile("../../docker-compose.yml")
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no docker-compose.yml here (image build context)")
	}
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]struct {
			Command     []string          `yaml:"command"`
			Environment map[string]string `yaml:"environment"`
			Volumes     []string          `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	s, ok := c.Services["socket-proxy-prune"]
	if !ok {
		t.Fatal("no socket-proxy-prune service")
	}
	if strings.Join(s.Command, " ") != "haproxy -f /etc/farranest/prune.cfg" || !slices.Contains(s.Volumes, "./deploy/socket-proxy/prune.cfg:/etc/farranest/prune.cfg:ro") {
		t.Fatalf("prune proxy does not run its own config: %+v", s)
	}
	if len(s.Environment) > 0 {
		t.Fatalf("tecnativa variables are ignored with the own config and mislead: %v", s.Environment)
	}
	cfg, err := os.ReadFile("../../deploy/socket-proxy/prune.cfg")
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, l := range strings.Split(string(cfg), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "http-request") {
			rules = append(rules, l)
		}
	}
	want := []string{
		`http-request allow if METH_POST { path,url_dec -m reg -i ^(/v[0-9.]+)?/(images|build)/prune$ }`,
		`http-request deny`,
	}
	if strings.Join(rules, "\n") != strings.Join(want, "\n") {
		t.Fatalf("prune.cfg rules:\n%s", strings.Join(rules, "\n"))
	}
	re := regexp.MustCompile(`^(/v[0-9.]+)?/(images|build)/prune$`)
	for path, allow := range map[string]bool{
		"/images/prune": true, "/v1.47/build/prune": true,
		"/images/create": false, "/images/x/tag": false, "/images/load": false, "/build": false, "/images/prune/x": false,
	} {
		if re.MatchString(path) != allow {
			t.Errorf("%s: allowed=%v", path, !allow)
		}
	}
}
