package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/exam/api"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/perfiles"
)

// inventoryCase is what the pilot found and the rules can't name.
type inventoryCase struct {
	exam.Case `yaml:",inline"`
	Kind      string `yaml:"kind"` // service | device
	Items     []struct {
		ID     string `yaml:"id"`
		Name   string `yaml:"name"`
		Ref    string `yaml:"ref"`
		URL    string `yaml:"url"`
		Vendor string `yaml:"vendor"`
		IP     string `yaml:"ip"`
		// What to suggest; an item with none of these is to be left out.
		Groups []string `yaml:"groups"` // any of them
		Icon   string   `yaml:"icon"`   // only when the list has the app's own
		Says   string   `yaml:"says"`   // in the device's name
	} `yaml:"items"`
}

func suggest(c *inventoryCase, a perfiles.Runner) string {
	var items []map[string]string
	for _, x := range c.Items {
		if c.Kind == "service" {
			items = append(items, map[string]string{"id": x.ID, "name": x.Name, "ref": x.Ref, "url": x.URL})
		} else {
			items = append(items, map[string]string{"id": x.ID, "vendor": x.Vendor, "ip": x.IP})
		}
	}
	ans, err := AISuggester{Agents: a}.Suggest(context.Background(), c.Kind, items)
	if err != nil {
		return ""
	}
	return c.grade(ans)
}

// grade is "wrong" when an item gets something it shouldn't, and "left-out"
// when one lacks something it should have.
func (c *inventoryCase) grade(ans map[string]map[string]string) string {
	right, missing := false, false
	for _, x := range c.Items {
		// What production would keep of it.
		icon, group, name := ans[x.ID]["icon"], ans[x.ID]["group"], cleanName(ans[x.ID]["name"])
		if _, ok := Icons[icon]; !ok {
			icon = ""
		}
		if !validGroup(group) {
			group = ""
		}
		due := len(x.Groups) > 0
		bad := group != "" && !slices.Contains(x.Groups, group) || icon != "" && (!due || x.Icon != "" && icon != x.Icon)
		lacks := group == "" || x.Icon != "" && icon == ""
		if c.Kind == "device" {
			due = x.Says != ""
			bad = name != "" && (!due || !strings.Contains(strings.ToLower(name), x.Says))
			lacks = name == ""
		}
		switch {
		case bad:
			return "wrong"
		case due && lacks:
			missing = true
		case due:
			right = true
		}
	}
	if missing || !right {
		return "left-out"
	}
	return "right"
}

// inventoryReader answers the API with the case's services or devices.
type inventoryReader struct{ c *inventoryCase }

func (r inventoryReader) Do(_ context.Context, _ caller.Caller, _, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	seen := time.Now().Add(-time.Hour)
	services, devices, containers := []api.Service{}, []network.Device{}, []fleet.ContainerView{}
	nodes := map[string]homelab.NodeDetail{}
	node := func(id, kind, label string) {
		nodes[id] = homelab.NodeDetail{Node: homelab.Node{ID: id, Kind: kind, Label: label, Status: "up", ChangedAt: seen}}
	}
	for i, x := range r.c.Items {
		if r.c.Kind == "device" {
			devices = append(devices, network.Device{MAC: x.ID, IP: x.IP, Vendor: x.Vendor, Online: true, New: true, FirstSeen: seen, LastSeen: seen})
			node("dev:"+x.ID, "device", x.IP)
			continue
		}
		s := api.Service{ID: int64(i + 1), Name: x.Name, URL: x.URL, Source: "manual", Order: i, CreatedAt: seen.UnixMilli(), Status: "up"}
		fmt.Sscan(x.ID, &s.ID)
		if project, name, ok := strings.Cut(x.Ref, "/"); ok {
			s.Source, s.SourceRef = "docker", x.Ref
			id := "1:" + name
			containers = append(containers, fleet.ContainerView{ID: id, MachineID: 1, Name: name, Image: name + ":latest", State: "running",
				ComposeProject: &project, ComposeService: &name, ServiceID: &s.ID})
			node("ctr:"+id, "container", name)
		}
		services = append(services, s)
	}
	p, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/"), "?")
	p, _ = url.PathUnescape(p)
	var v any
	switch p {
	case "services":
		v = services
	case "devices":
		v = devices
	case "containers":
		v = containers
	default:
		n, ok := nodes[strings.TrimPrefix(p, "homelab/nodes/")]
		if !ok {
			return 404, json.RawMessage(`{"error":"not found"}`), nil
		}
		v = n
	}
	b, err := api.Encode(v)
	return 200, b, err
}

// TestExamInventory measures the names, icons and groups the inventory agent
// suggests to the pilot (internal/exam/README.md).
func TestExamInventory(t *testing.T) {
	exam.Run(t, inventoryExam, askInventory)
}

var inventoryExam = exam.Exam{Name: "inventory-pilot", Order: []string{"wrong", "right", "left-out"}, Agent: "inventory", Modes: []string{"pilot"}}

func askInventory(_ *testing.T, m *exam.Model, c *inventoryCase) string {
	m.Use(inventoryReader{c})
	return suggest(c, m)
}

func TestExamInventoryTools(t *testing.T) {
	exam.CheckTools(t, inventoryExam, askInventory, func(c *inventoryCase) map[string]string {
		calls := map[string]string{"list_services": `{}`, "list_devices": `{}`, "list_containers": `{}`}
		if c.Kind == "device" {
			calls["get_homelab_node"] = fmt.Sprintf(`{"nodeId":%q}`, "dev:"+c.Items[0].ID)
		} else if _, name, ok := strings.Cut(c.Items[0].Ref, "/"); ok {
			calls["get_homelab_node"] = fmt.Sprintf(`{"nodeId":%q}`, "ctr:1:"+name)
		}
		return calls
	})
}

func TestExamInventoryGrade(t *testing.T) {
	cases, err := exam.Load[inventoryCase](exam.Adjustment, "inventory-pilot")
	if err != nil {
		t.Fatal(err)
	}
	c := &cases[slices.IndexFunc(cases, func(c inventoryCase) bool { return c.ID == "a-002" })]
	type item = map[string]string
	for name, x := range map[string]struct {
		first, second item
		want          string
	}{
		"both":         {item{"icon": "jellyfin", "group": "Media"}, item{"icon": "vaultwarden", "group": "Security"}, "right"},
		"no group":     {item{"icon": "jellyfin"}, item{"icon": "vaultwarden", "group": "Security"}, "left-out"},
		"no icon":      {item{"group": "Media"}, item{"icon": "vaultwarden", "group": "Security"}, "left-out"},
		"another icon": {item{"icon": "vaultwarden", "group": "Media"}, item{"icon": "vaultwarden", "group": "Security"}, "wrong"},
		"bad group":    {item{"icon": "jellyfin", "group": "Security"}, item{}, "wrong"},
	} {
		if got := c.grade(map[string]map[string]string{"21": x.first, "22": x.second}); got != x.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestExamInventoryFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[inventoryCase](group, "inventory-pilot")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			var question string
			suggest(c, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
				question = user
				return "", errors.New("only the question")
			}))
			for _, q := range c.Quotes {
				if !strings.Contains(question, q) {
					t.Errorf("%s: the agent does not get a quote", c.ID)
				}
			}
			for _, x := range c.Items {
				if _, _, ok := Classify(x.Name, x.Ref); ok {
					t.Errorf("%s: the rules already know one", c.ID)
				}
				for _, g := range x.Groups {
					if !validGroup(g) {
						t.Errorf("%s: there is no such group", c.ID)
					}
				}
				if _, ok := Icons[x.Icon]; x.Icon != "" && !ok {
					t.Errorf("%s: there is no such icon", c.ID)
				}
			}
			if got := suggest(c, perfiles.Func(func(context.Context, string, string) (string, error) { return "{}", nil })); got != "left-out" {
				t.Errorf("%s: with no suggestions it is graded wrong", c.ID)
			}
		}
	}
}
