package pilot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/exam"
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
	verdict := "left-out"
	for _, x := range c.Items {
		// What production would keep of it.
		icon, group, name := ans[x.ID]["icon"], ans[x.ID]["group"], cleanName(ans[x.ID]["name"])
		if _, ok := Icons[icon]; !ok {
			icon = ""
		}
		if !validGroup(group) {
			group = ""
		}
		said, due := group != "" || icon != "", len(x.Groups) > 0
		right := slices.Contains(x.Groups, group) && (x.Icon == "" || icon == x.Icon)
		if c.Kind == "device" {
			said, due = name != "", x.Says != ""
			right = due && strings.Contains(strings.ToLower(name), x.Says)
		}
		switch {
		case said && !right:
			return "wrong"
		case due && !said:
			verdict = "missing"
		case due && verdict == "left-out":
			verdict = "right"
		}
	}
	if verdict == "missing" {
		return "left-out"
	}
	return verdict
}

// TestExamInventory measures the names, icons and groups the inventory agent
// suggests to the pilot (internal/exam/README.md).
func TestExamInventory(t *testing.T) {
	exam.Run(t, exam.Exam{Name: "inventory-pilot", Order: []string{"wrong", "right", "left-out"}, Agent: "inventory", Modes: []string{"pilot"}},
		func(t *testing.T, m *exam.Model, c *inventoryCase) string { return suggest(c, m) })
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
			for k, q := range c.Quotes {
				if !strings.Contains(question, q) {
					t.Errorf("%s: the agent does not get the quote %q", c.ID, k)
				}
			}
			for _, x := range c.Items {
				if _, _, ok := Classify(x.Name, x.Ref); ok {
					t.Errorf("%s: the rules already know %q", c.ID, x.Name)
				}
				for _, g := range x.Groups {
					if !validGroup(g) {
						t.Errorf("%s: group %q", c.ID, g)
					}
				}
				if _, ok := Icons[x.Icon]; x.Icon != "" && !ok {
					t.Errorf("%s: icon %q", c.ID, x.Icon)
				}
			}
			if got := suggest(c, perfiles.Func(func(context.Context, string, string) (string, error) { return "{}", nil })); got != "left-out" {
				t.Errorf("%s: with no suggestions it is %q", c.ID, got)
			}
		}
	}
}
