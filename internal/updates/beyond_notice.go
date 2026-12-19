package updates

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/versions"
)

// beyondKey holds, per container, the last version outside its rule that a
// notice announced. It lives in kv, not in update_items, so a container that
// drops out of the inventory for a while is not announced again.
const beyondKey = "updates.beyond.notified"

// noticeBeyond sends one info notice per check listing the containers whose
// newest version outside their rule (Beyond, kept out by the strategy, not
// waiting for a person) has not been announced yet. A version is announced
// once, and a patch over the last one announced is not announced at all
// (what is kept stays the last one announced, so a run of patches stays
// quiet until a minor or major arrives).
func (m *Manager) noticeBeyond(ctx context.Context, items []*Item) {
	if m.Notify == nil {
		return
	}
	seen := map[string]string{}
	var raw string
	if m.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, beyondKey).Scan(&raw) == nil {
		json.Unmarshal([]byte(raw), &seen)
	}
	var fresh []*Item
	for _, it := range items {
		b := it.Beyond
		// Held: a major the rule allows that waits for a person; its approval says so.
		if b == nil || b.Held != "" || b.Tag == it.SkippedTag {
			continue
		}
		if last := seen[it.ContainerID]; last == b.Tag || last != "" && versions.Classify(last, b.Tag) == "patch" {
			continue
		}
		seen[it.ContainerID] = b.Tag
		fresh = append(fresh, it)
	}
	if len(fresh) == 0 {
		return
	}
	n := notify.Notification{Kind: "update.beyond", Severity: notify.SeverityInfo, Tags: []string{"package", "sparkles"}}
	if len(fresh) == 1 {
		it := fresh[0]
		n.Title = fmt.Sprintf("New version outside its rule: %s", it.Name)
		n.Message = fmt.Sprintf("%s runs %s; %s is out. Farranest does not apply it on its own: update it by hand when you are ready.", it.Name, it.CurrentTag, it.Beyond.Tag)
		n.Click = m.link("/#/updates/" + url.PathEscape(it.ContainerID))
	} else {
		// The list is names and versions: the title says the rest, in the notice's language.
		n.Title = fmt.Sprintf("New versions outside their rules, not applied on their own: %d containers", len(fresh))
		lines := make([]string, 0, len(fresh))
		for _, it := range fresh {
			lines = append(lines, fmt.Sprintf("%s: %s → %s", it.Name, it.CurrentTag, it.Beyond.Tag))
		}
		n.Message = strings.Join(lines, "\n")
		n.Click = m.link("/#/updates")
	}
	m.Notify(n)
	b, _ := json.Marshal(seen)
	if _, err := m.DB.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, beyondKey, string(b)); err != nil {
		m.log().Warn("updates: could not record the versions announced", "err", err)
	}
}

func (m *Manager) link(path string) string {
	if m.PublicURL == nil || m.PublicURL() == "" {
		return ""
	}
	return strings.TrimRight(m.PublicURL(), "/") + path
}
