package demo

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/maskedit"
)

// compose is the file the demo shows for an app, with the changes made to it.
func (a *agent) compose(app string) string {
	if s, ok := a.files[app]; ok {
		return s
	}
	return "services:\n  " + app + ":\n    restart: unless-stopped\n    mem_limit: 512m\n    environment:\n      TZ: Etc/UTC\n"
}

func version(s string) string { return strings.TrimPrefix(demoDigest(s), "sha256:") }

// demoFree is the demo's short version of what an agent lets through.
var demoFree = []string{"mem_limit", "cpus", "restart", "pids_limit"}

func (a *agent) edit(name string, args any) (any, error) {
	b, _ := json.Marshal(args)
	var q agentproto.EditArgs
	json.Unmarshal(b, &q)
	switch name {
	case "edit.up", "edit.end":
		return struct{}{}, nil
	case "edit.restore":
		c, ok := a.changes[q.ID]
		if !ok {
			return nil, errors.New(agentproto.NoEdit + " " + q.ID)
		}
		a.files[c[0]] = c[1]
		return agentproto.EditRestored{Changed: true}, nil
	}
	raw := a.compose(q.Container)
	if !strings.HasSuffix(q.Path, "/compose.yaml") {
		return nil, errors.New(q.Path + " is not among the files this app declares")
	}
	if q.Version != "" && q.Version != version(raw) {
		return nil, errors.New("the file has changed since it was read: read it again")
	}
	c, err := maskedit.Apply("compose", q.Path, raw, q.Old, q.New)
	if err != nil {
		return nil, err
	}
	p := agentproto.EditPreview{Path: q.Path, Kind: "compose", Service: q.Container, Version: version(raw), Diff: maskedit.Diff(c.Before, c.After), Free: true, Why: []string{}, Keys: []string{}}
	for _, l := range p.Diff {
		key, _, _ := strings.Cut(strings.TrimSpace(l.Text), ":")
		if l.Op == " " || slices.Contains(p.Keys, "services."+q.Container+"."+key) {
			continue
		}
		p.Keys = append(p.Keys, "services."+q.Container+"."+key)
		if !slices.Contains(demoFree, key) {
			p.Free, p.Why = false, []string{"it changes more than limits, restarts and health check times"}
		}
	}
	p.State = version(q.Path + raw + c.Raw)
	if name == "edit.apply" {
		if !p.Free && !q.Approved {
			return nil, errors.New("needs_person: " + strings.Join(p.Why, "; "))
		}
		if a.files == nil {
			a.files, a.changes = map[string]string{}, map[string][2]string{}
		}
		a.changes[q.ID] = [2]string{q.Container, raw}
		a.files[q.Container] = c.Raw
	}
	return p, nil
}

// file is the compose of an app as look.files lists it.
func (a *agent) file(path, app string) agentproto.LookFile {
	s := a.compose(app)
	return agentproto.LookFile{Path: path, Kind: "compose", Bytes: int64(len(s)), Modified: time.Now().AddDate(0, -1, 0).UnixMilli(), Content: s, Version: version(s)}
}
