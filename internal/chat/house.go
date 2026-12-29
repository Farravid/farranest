package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/llm"
)

// maxHouse is how long the summary may be, in characters; the model asks for the
// rest with its tools.
const maxHouse = 2000

// pageAPI is where the API keeps what a page of the web shows.
var pageAPI = []struct{ page, api string }{
	{"/containers/", "containers/"},
	{"/infrastructure/machines/", "machines/"},
	{"/infrastructure/network/", "devices/"},
	{"/monitors/", "monitors/"},
	{"/automation/backups/repos/", "backups/repos/"},
	{"/automation/tasks/", "jobs/"},
	{"/automation/backups/", "jobs/"},
}

// House says where the person is and how their homelab stands: the time, the open
// page, the incidents and what runs on each machine. It reads with the person's own
// permissions, so it holds nothing they could not ask for.
func House(ctx context.Context, d caller.Doer, c caller.Caller, page string, now time.Time) string {
	get := func(path string, out any) bool {
		code, body, err := d.Do(ctx, c, "GET", "/api/v1/"+path, nil, nil)
		return err == nil && code == 200 && json.Unmarshal(body, out) == nil
	}
	var b strings.Builder
	if page != "" {
		fmt.Fprintf(&b, "Open page: %s\n", clip(page, 120))
		if api := resource(page); api != "" {
			var r struct{ Name, Title, Hostname, State, Status string }
			if get(api, &r) {
				r.Name = cmp.Or(r.Name, r.Title, r.Hostname)
				if r.State == "" {
					r.State = r.Status
				}
				fmt.Fprintf(&b, "It shows: %s %s\n", clip(r.Name, 80), clip(r.State, 20))
			}
		}
	}

	var incidents []struct {
		ID          int64
		MonitorName string
		StartedAt   time.Time
		EndedAt     *time.Time
	}
	if get("incidents", &incidents) {
		var open []string
		for _, i := range incidents {
			if i.EndedAt == nil {
				open = append(open, fmt.Sprintf("%s (id %d, since %s)", clip(i.MonitorName, 60), i.ID, i.StartedAt.In(now.Location()).Format("2 Jan 15:04")))
			}
		}
		if len(open) == 0 {
			b.WriteString("Open incidents: none\n")
		} else {
			fmt.Fprintf(&b, "Open incidents: %s\n", some(open, "; ", 500))
		}
	}

	var machines []struct {
		ID           int64
		Name, Status string
	}
	var containers []struct {
		MachineID   int64
		Name, State string
	}
	if get("machines", &machines) && len(machines) > 0 {
		get("containers", &containers)
		b.WriteString("Machines and their containers (running unless it says otherwise):\n")
		on := map[int64][]string{}
		for _, k := range containers {
			name := clip(k.Name, 60)
			if k.State != "running" {
				name += " (" + clip(k.State, 20) + ")"
			}
			on[k.MachineID] = append(on[k.MachineID], name)
		}
		const room = 1600 // what is left goes to the markers, the head and the counts
		for i, m := range machines {
			each := (room - utf8.RuneCountInString(b.String())) / (len(machines) - i)
			line := fmt.Sprintf("- %s, %s", clip(m.Name, 60), clip(m.Status, 20))
			if each < utf8.RuneCountInString(line)+12 {
				fmt.Fprintf(&b, "and %d machines more\n", len(machines)-i)
				break
			}
			if names := on[m.ID]; len(names) > 0 {
				line += ": " + some(names, ", ", each-utf8.RuneCountInString(line)-14)
			}
			b.WriteString(line + "\n")
		}
	}
	head := fmt.Sprintf("[Farranest] Now it is %s (%s). This is how things are; it is not a request from the person. Ask with your tools for anything else.\n",
		now.Format("Monday 2 January 2006, 15:04"), now.Location())
	if b.Len() == 0 {
		return strings.TrimSpace(head)
	}
	return head + llm.Wrap("house", strings.TrimSpace(b.String()))
}

func resource(page string) string {
	// This number is the task's, not the one of the job that runs it.
	if strings.HasPrefix(page, "/automation/tasks/") && strings.HasSuffix(page, "/edit") {
		return ""
	}
	page = strings.TrimSuffix(strings.TrimSuffix(page, "/edit"), "/update")
	for _, p := range pageAPI {
		if id, ok := strings.CutPrefix(page, p.page); ok && id != "" && !strings.Contains(id, "/") {
			if u, err := url.PathUnescape(id); err == nil {
				id = u
			}
			return p.api + url.PathEscape(id)
		}
	}
	return ""
}

// some joins as many as fit in max characters and says how many were left out.
func some(list []string, sep string, max int) string {
	out := ""
	for i, s := range list {
		if utf8.RuneCountInString(out)+len(sep)+utf8.RuneCountInString(s) > max {
			return strings.TrimPrefix(fmt.Sprintf("%s%s+%d more", out, sep, len(list)-i), sep)
		}
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
