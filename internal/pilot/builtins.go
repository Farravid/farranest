package pilot

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/pilotgate"
)

func builtins() []*Handler {
	return append(incidentHandlers(), []*Handler{
		{ID: pilotgate.ServicesAccept, Title: "Accept detected services",
			Description: "Adds the services Farranest detects (Docker, the reverse proxy, systemd) to Overview, each with a monitor with sensible settings.",
			Reversible:  true, Apply: applyAccept, AfterDone: afterAccept, Undo: undoAccept,
			VerifyAfter: 2 * time.Minute, Verify: verifyService},
		{ID: pilotgate.ServicesClassify, Title: "Set icon and group",
			Description: "Picks the icon and group of services that have none, from their name and source.",
			Reversible:  true, Apply: applyClassify, Undo: undoClassify},
		{ID: pilotgate.DevicesName, Title: "Name network devices",
			Description: "Names unnamed devices from their mDNS, NetBIOS or DNS name and, when they announce none, from their maker.",
			Reversible:  true, Apply: applyName, Undo: undoName},
		{ID: pilotgate.ThresholdsTune, Title: "Tune thresholds that give false alarms",
			Description: "When a threshold or a check often alerts about things that fix themselves within minutes, loosens it one step (up to a limit) and undoes that if it keeps alerting.",
			Reversible:  true, Apply: applyTune, Undo: undoTune,
			VerifyAfter: 24 * time.Hour, Verify: verifyTune},
		{ID: pilotgate.UpdatesPatch, Title: "Apply patch updates",
			Description: "Applies low-risk patch and digest updates within the window, with the verification and automatic rollback of Updates.",
			Reversible:  true, Apply: applyUpdate, AfterDone: afterUpdate,
			VerifyAfter: time.Minute, Verify: verifyUpdate},
		{ID: pilotgate.RunbooksOnAlert, Title: "Run runbooks on an alert",
			Description: "When a container raises an alert and has a runbook (for example, restarting it), runs it once and checks that the alert closes. With the AI on, the Vigilante agent decides after its diagnosis (it may pick the usual cause, or leave things alone); if the AI fails, the rule decides.",
			Reversible:  true, Once: true, Apply: applyRunbook,
			VerifyAfter: verifyFirst, Verify: verifyRunbook},
		{ID: pilotgate.ConfigEdit, Title: "Change the configuration of an app",
			Description: "When a wrong setting causes an alert, prepares the change of its compose file or configuration for a person to approve. If the app does not work with it, the file goes back as it was.",
			Locked:      "a change of configuration waits for a person", Once: true, Reversible: true, Apply: applyEdit, Undo: undoEdit,
			VerifyAfter: verifyFirst, Verify: verifyEdit},
		{ID: pilotgate.CommandRun, Title: "Run a command on a machine",
			Description: "When only a command fixes an alert, leaves it prepared for an administrator to read and approve in Farranest. It runs once, on a machine whose agent allows commands, and it can't be undone.",
			Locked:      "a command waits for a person", Once: true, Apply: applyCommand,
			VerifyAfter: verifyFirst, Verify: verifyCommand},
		{ID: pilotgate.MonitorsArchive, Title: "Archive checks of services that no longer exist",
			Description: "When a container or a proxy route has been gone for 2 minutes, archives the service and its checks. While this action is on automatic, what the pilot archived is deleted 30 days later; what anyone else archived stays.",
			Reversible:  true, Apply: applyArchive, Undo: undoArchive},
	}...)
}

// --- services.accept ---

type acceptParams struct {
	DiscoveredID int64 `json:"discoveredId"`
}

type serviceRef struct {
	ServiceID int64 `json:"serviceId"`
	// Created are the monitors accept made. Adopted are monitors that already
	// existed (the container's, which Farranest watches on its own) and accept tied
	// to the service. Created nil: an action from before they were recorded.
	Created *[]int64 `json:"created,omitempty"`
	Adopted []int64  `json:"adopted,omitempty"`
}

const allMonitors = "/api/v1/monitors?all=1&archived=1"

func applyAccept(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in acceptParams
	if err := a.param(&in); err != nil || in.DiscoveredID == 0 {
		return nil, "", errors.New("the detected service is missing")
	}
	var before []monRow
	if err := p.read(ctx, allMonitors, &before); err != nil {
		return nil, "", err
	}
	had := map[int64]bool{}
	for _, m := range before {
		had[m.ID] = m.ServiceID == nil
	}
	var row struct {
		ID int64 `json:"id"`
	}
	if err := p.call(ctx, []string{"admin"}, "POST", fmt.Sprintf("/api/v1/discovered/%d/accept", in.DiscoveredID), map[string]any{"createMonitor": true}, nil, &row); err != nil {
		return nil, "", err
	}
	ref := serviceRef{ServiceID: row.ID, Created: &[]int64{}}
	var after []monRow
	p.read(ctx, allMonitors, &after)
	for _, m := range after {
		if m.ServiceID == nil || *m.ServiceID != row.ID {
			continue
		}
		if free, existed := had[m.ID]; !existed {
			*ref.Created = append(*ref.Created, m.ID)
		} else if free {
			ref.Adopted = append(ref.Adopted, m.ID)
		}
	}
	return ref, "/", nil
}

// afterAccept: Home incorporated it itself; its own "Farranest added"
// item in the summary is how a person undoes it.
func afterAccept(ctx context.Context, p *Pilot, a *Action) (any, string) { return nil, "/" }

func verifyService(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var ref serviceRef
	if !a.memo(&ref) {
		return false, "", nil
	}
	var svcs []svcRow
	if err := p.read(ctx, "/api/v1/services?archived=1", &svcs); err != nil {
		return true, "", nil
	}
	for _, s := range svcs {
		if s.ID == ref.ServiceID {
			if s.MonitorID == nil {
				return false, "The service is on Overview", nil // Farranest itself has none
			}
			return false, "The service is on Overview with its monitor", nil
		}
	}
	return false, "", errors.New("the service is no longer on Overview")
}

func undoAccept(ctx context.Context, p *Pilot, a *Action) error {
	var ref serviceRef
	if !a.memo(&ref) {
		return ErrNotUndoable
	}
	created, adopted := []int64{}, ref.Adopted
	if ref.Created != nil {
		created = *ref.Created
	} else {
		// Recorded before Created existed: a container monitor may predate
		// the service, so it is let go, never deleted.
		var mons []monRow
		p.read(ctx, allMonitors, &mons)
		for _, m := range mons {
			if m.ServiceID != nil && *m.ServiceID == ref.ServiceID {
				if m.Type == "docker" {
					adopted = append(adopted, m.ID)
				} else {
					created = append(created, m.ID)
				}
			}
		}
	}
	// Undoing the pilot's own addition removes exactly what it added: that
	// takes the destructive routes, never anything else. What it adopted is
	// untied first, or deleting the service would take it along.
	for _, id := range adopted {
		if err := p.call(ctx, []string{"admin"}, "PATCH", fmt.Sprintf("/api/v1/monitors/%d", id), map[string]any{"serviceId": nil}, nil, nil); err != nil && !isNotFound(err) {
			return err
		}
	}
	for _, id := range created {
		if err := p.call(ctx, []string{"destructive"}, "DELETE", fmt.Sprintf("/api/v1/monitors/%d", id), nil, nil, nil); err != nil && !isNotFound(err) {
			return err
		}
	}
	if err := p.call(ctx, []string{"destructive"}, "DELETE", fmt.Sprintf("/api/v1/services/%d", ref.ServiceID), nil, nil, nil); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// --- services.classify ---

type svcRow struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Group     string `json:"group"`
	Icon      string `json:"icon"`
	Source    string `json:"source"`
	SourceRef string `json:"sourceRef"`
	MonitorID *int64 `json:"monitorId"`
	Archived  bool   `json:"archived"`
}

type classifyParams struct {
	ServiceID int64   `json:"serviceId"`
	Icon      *string `json:"icon,omitempty"`
	Group     *string `json:"group,omitempty"`
}

func applyClassify(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in classifyParams
	if err := a.param(&in); err != nil {
		return nil, "", err
	}
	var cur svcRow
	if err := p.findService(ctx, in.ServiceID, &cur); err != nil {
		return nil, "", err
	}
	body := map[string]any{}
	prev := classifyParams{ServiceID: in.ServiceID}
	if in.Icon != nil && cur.Icon == "" {
		body["icon"], prev.Icon = *in.Icon, &cur.Icon
	}
	if in.Group != nil && cur.Group == "" {
		body["group"], prev.Group = *in.Group, &cur.Group
	}
	if len(body) == 0 {
		return nil, "", errors.New("it already has an icon and a group")
	}
	if err := p.call(ctx, []string{"admin"}, "PATCH", fmt.Sprintf("/api/v1/services/%d", in.ServiceID), body, nil, nil); err != nil {
		return nil, "", err
	}
	return prev, "/", nil
}

func undoClassify(ctx context.Context, p *Pilot, a *Action) error {
	var prev classifyParams
	if !a.memo(&prev) {
		return ErrNotUndoable
	}
	body := map[string]any{}
	if prev.Icon != nil {
		body["icon"] = *prev.Icon
	}
	if prev.Group != nil {
		body["group"] = *prev.Group
	}
	return p.call(ctx, []string{"admin"}, "PATCH", fmt.Sprintf("/api/v1/services/%d", prev.ServiceID), body, nil, nil)
}

func (p *Pilot) findService(ctx context.Context, id int64, out *svcRow) error {
	var svcs []svcRow
	if err := p.read(ctx, "/api/v1/services?archived=1", &svcs); err != nil {
		return err
	}
	for _, s := range svcs {
		if s.ID == id {
			*out = s
			return nil
		}
	}
	return errors.New("the service no longer exists")
}

func (p *Pilot) detectClassify(ctx context.Context, ai *aiRound) []pilotgate.Request {
	var svcs []svcRow
	if err := p.read(ctx, "/api/v1/services", &svcs); err != nil {
		ai.failed = true
		return nil
	}
	var out []pilotgate.Request
	var unknown []svcRow
	for _, s := range svcs {
		if s.Icon != "" && s.Group != "" {
			continue
		}
		icon, group, ok := Classify(s.Name, s.SourceRef)
		if !ok {
			unknown = append(unknown, s)
			continue
		}
		out = append(out, classifyRequest(s, icon, group, "rule", fmt.Sprintf("“%s” matches %s", s.Name, icon)))
	}
	if len(unknown) > 0 {
		items := make([]map[string]string, 0, len(unknown))
		for _, s := range unknown {
			items = append(items, map[string]string{"id": strconv.FormatInt(s.ID, 10), "name": s.Name, "ref": s.SourceRef, "url": s.URL})
		}
		ans, _ := ai.ask(ctx, "service", items)
		for _, s := range unknown {
			x := ans[strconv.FormatInt(s.ID, 10)]
			icon, group := x["icon"], x["group"]
			if _, ok := Icons[icon]; !ok {
				icon = ""
			}
			if !validGroup(group) {
				group = ""
			}
			if icon == "" && group == "" {
				continue
			}
			why := x["why"]
			if len([]rune(why)) > 160 {
				why = string([]rune(why)[:160])
			}
			out = append(out, classifyRequest(s, icon, group, "ai", strings.TrimSpace("The AI suggests it. "+why)))
		}
	}
	return out
}

func classifyRequest(s svcRow, icon, group, source, why string) pilotgate.Request {
	in := classifyParams{ServiceID: s.ID}
	if s.Icon == "" && icon != "" {
		in.Icon = &icon
	}
	if s.Group == "" && group != "" {
		in.Group = &group
	}
	var title string
	switch {
	case in.Icon != nil && in.Group != nil:
		title = fmt.Sprintf("Give %s the icon “%s” and the group “%s”", s.Name, icon, group)
	case in.Icon != nil:
		title = fmt.Sprintf("Give %s the icon “%s”", s.Name, icon)
	default:
		title = fmt.Sprintf("Give %s the group “%s”", s.Name, group)
	}
	b, _ := json.Marshal(in)
	return pilotgate.Request{Action: pilotgate.ServicesClassify, Target: fmt.Sprintf("service:%d", s.ID),
		Title: title, Reason: why, Source: source, Params: b}
}

// --- devices.name ---

type devRow struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Vendor   string `json:"vendor"`
	Random   bool   `json:"random"`
	Hostname string `json:"hostname"`
	Name     string `json:"name"`
	Names    struct {
		MDNS    string `json:"mdns"`
		NetBIOS string `json:"netbios"`
		DNS     string `json:"dns"`
	} `json:"names"`
}

type nameParams struct {
	MAC  string `json:"mac"`
	Name string `json:"name"`
}

func applyName(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in nameParams
	if err := a.param(&in); err != nil || in.MAC == "" || in.Name == "" {
		return nil, "", errors.New("the device or the name is missing")
	}
	var cur devRow
	if err := p.read(ctx, "/api/v1/devices/"+esc(in.MAC), &cur); err != nil {
		return nil, "", err
	}
	if cur.Name != "" {
		return nil, "", errors.New("it already has a name: " + cur.Name)
	}
	if err := p.call(ctx, []string{"admin"}, "PATCH", "/api/v1/devices/"+esc(in.MAC), map[string]any{"name": in.Name}, nil, nil); err != nil {
		return nil, "", err
	}
	return nameParams{MAC: in.MAC}, "/network/" + in.MAC, nil
}

func undoName(ctx context.Context, p *Pilot, a *Action) error {
	var prev nameParams
	if !a.memo(&prev) {
		return ErrNotUndoable
	}
	return p.call(ctx, []string{"admin"}, "PATCH", "/api/v1/devices/"+esc(prev.MAC), map[string]any{"name": ""}, nil, nil)
}

func (p *Pilot) detectNames(ctx context.Context, ai *aiRound) []pilotgate.Request {
	var devs []devRow
	if err := p.read(ctx, "/api/v1/devices?filter=all", &devs); err != nil {
		ai.failed = true
		return nil
	}
	var out []pilotgate.Request
	var unknown []devRow
	for _, d := range devs {
		if d.Name != "" || d.MAC == "" {
			continue
		}
		var from, src string
		switch {
		case d.Names.MDNS != "":
			from, src = d.Names.MDNS, "mDNS"
		case d.Names.NetBIOS != "":
			from, src = d.Names.NetBIOS, "NetBIOS"
		case d.Names.DNS != "":
			from, src = d.Names.DNS, "DNS"
		case d.Hostname != "":
			from = d.Hostname
		}
		if n := PrettyName(from); n != "" {
			why := fmt.Sprintf("Announces itself as “%s” over %s", from, src)
			if src == "" {
				why = fmt.Sprintf("Its hostname is “%s”", from)
			}
			out = append(out, nameRequest(d, n, "rule", why))
			continue
		}
		if d.Vendor != "" && !d.Random && !virtualCard.MatchString(d.Vendor) {
			unknown = append(unknown, d)
		}
	}
	suggested, waits := map[string]bool{}, false
	if len(unknown) > 0 {
		items := make([]map[string]string, 0, len(unknown))
		for _, d := range unknown {
			items = append(items, map[string]string{"id": d.MAC, "vendor": d.Vendor, "ip": d.IP})
		}
		ans, wait := ai.ask(ctx, "device", items)
		waits = wait
		for _, d := range unknown {
			n := cleanName(ans[d.MAC]["name"])
			if n == "" {
				continue
			}
			suggested[d.MAC] = true
			out = append(out, nameRequest(d, n, "ai", "The AI infers it from the maker (“"+d.Vendor+"”) and the address"))
		}
	}
	if waits {
		return out
	}
	for _, d := range unknown {
		if suggested[d.MAC] {
			continue
		}
		if n := VendorName(d.Vendor, d.IP); n != "" {
			out = append(out, nameRequest(d, n, "rule", "Announces no name; using its maker (“"+d.Vendor+"”) and its IP"))
		}
	}
	return out
}

var plainName = regexp.MustCompile(`^[\p{L}\p{N} ._()'-]{1,40}$`)

func cleanName(s string) string {
	s = strings.TrimSpace(s)
	if !plainName.MatchString(s) {
		return ""
	}
	return s
}

func nameRequest(d devRow, name, source, why string) pilotgate.Request {
	b, _ := json.Marshal(nameParams{MAC: d.MAC, Name: name})
	label := d.IP
	if label == "" {
		label = d.MAC
	}
	return pilotgate.Request{Action: pilotgate.DevicesName, Target: "device:" + d.MAC,
		Title: fmt.Sprintf("Name device %s “%s”", label, name), Reason: why, Source: source, Params: b}
}

// --- thresholds.tune ---

type monRow struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Type        string     `json:"type"`
	Retries     int        `json:"retries"`
	Metric      string     `json:"metric"`
	Above       float64    `json:"above"`
	Window      int        `json:"window"`
	MachineID   int64      `json:"machineId"`
	ServiceID   *int64     `json:"serviceId"`
	Paused      bool       `json:"paused"`
	ArchivedAt  *time.Time `json:"archivedAt"`
	Target      string     `json:"target"`
	Status      string     `json:"status"`
	StatusSince *time.Time `json:"statusSince"`
	ConfigKey   string     `json:"configKey"` // the configuration file manages it: hands off
}

type tuneParams struct {
	MonitorID int64  `json:"monitorId"`
	Name      string `json:"name"`
	Tune
}

func applyTune(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in tuneParams
	if err := a.param(&in); err != nil || in.MonitorID == 0 {
		return nil, "", errors.New("the check is missing")
	}
	cur, err := p.monitorValue(ctx, in.MonitorID, in.Field)
	if err != nil {
		return nil, "", err
	}
	if cur != in.From {
		return nil, "", thresholdChanged{}
	}
	if err := p.patchMonitor(ctx, in.MonitorID, in.Field, in.To); err != nil {
		return nil, "", err
	}
	return in, fmt.Sprintf("/uptime/%d", in.MonitorID), nil
}

func undoTune(ctx context.Context, p *Pilot, a *Action) error {
	var in tuneParams
	if !a.memo(&in) {
		return ErrNotUndoable
	}
	cur, err := p.monitorValue(ctx, in.MonitorID, in.Field)
	switch {
	case err != nil:
		return err
	case cur == in.From:
		return errBack
	case cur != in.To:
		return fmt.Errorf("the threshold is no longer the one I set (it is %g), so I left it as it is", cur)
	}
	return p.patchMonitor(ctx, in.MonitorID, in.Field, in.From)
}

// thresholdChanged answers an approval that came after somebody else changed
// the value: skipped, not failed, in the words of ErrChanged.
type thresholdChanged struct{}

func (thresholdChanged) Error() string { return ErrChanged.Error() }
func (thresholdChanged) Is(target error) bool {
	return target == ErrChanged || target == pilotgate.ErrSkipped
}

func (p *Pilot) monitorValue(ctx context.Context, id int64, field string) (float64, error) {
	var m monRow
	if err := p.read(ctx, fmt.Sprintf("/api/v1/monitors/%d", id), &m); err != nil {
		return 0, err
	}
	switch field {
	case "window":
		return float64(m.Window), nil
	case "retries":
		return float64(m.Retries), nil
	}
	return m.Above, nil
}

func (p *Pilot) patchMonitor(ctx context.Context, id int64, field string, v float64) error {
	var val any = v
	if field != "above" {
		val = int(v)
	}
	return p.call(ctx, []string{"admin"}, "PATCH", fmt.Sprintf("/api/v1/monitors/%d", id), map[string]any{field: val}, nil, nil)
}

// verifyTune: a day later, two or more short false alarms mean it didn't help.
func verifyTune(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var in tuneParams
	if !a.memo(&in) || a.AppliedAt == nil {
		return false, "", nil
	}
	var list []Incident
	if err := p.read(ctx, fmt.Sprintf("/api/v1/incidents?monitorId=%d", in.MonitorID), &list); err != nil {
		return true, "", nil
	}
	if n := FalseAlarms(list, in.MonitorID, *a.AppliedAt); n >= 2 {
		// Undoing it would write over what a person set since.
		cur, err := p.monitorValue(ctx, in.MonitorID, in.Field)
		if err != nil {
			return true, "", nil
		}
		if cur != in.To {
			return false, fmt.Sprintf("Kept giving %d false alarms in 24 h, but the threshold is no longer the one I set (it is %g), so I left it as it is", n, cur), nil
		}
		return false, "", fmt.Errorf("kept giving %d false alarms in 24 h", n)
	}
	return false, "No false alarms in the last 24 h", nil
}

func (p *Pilot) detectTune(ctx context.Context) []pilotgate.Request {
	var mons []monRow
	if err := p.read(ctx, "/api/v1/monitors?all=1", &mons); err != nil {
		return nil
	}
	var list []Incident
	if err := p.read(ctx, "/api/v1/incidents", &list); err != nil {
		return nil
	}
	now := p.now()
	var out []pilotgate.Request
	for _, m := range mons {
		if m.Paused || m.ArchivedAt != nil || m.ConfigKey != "" {
			continue
		}
		target := fmt.Sprintf("monitor:%d", m.ID)
		since := now.Add(-7 * 24 * time.Hour)
		// Only alarms after the last change count: the old ones led to it.
		if last := p.lastApplied(ctx, pilotgate.ThresholdsTune, target); last != nil && last.After(since) {
			since = *last
		}
		n := FalseAlarms(list, m.ID, since)
		if n < 4 {
			continue
		}
		t, ok := TuneFor(m.Type, m.Metric, m.Above, m.Window, m.Retries)
		if !ok {
			continue
		}
		b, _ := json.Marshal(tuneParams{MonitorID: m.ID, Name: m.Name, Tune: t})
		out = append(out, pilotgate.Request{Action: pilotgate.ThresholdsTune, Target: target,
			Title:  fmt.Sprintf("Tune “%s”: %s", m.Name, t.Reason),
			Reason: fmt.Sprintf("%d alerts in 7 days that lasted under 10 min and closed on their own, without anyone doing anything", n),
			Source: "rule", Params: b})
	}
	return out
}

func (p *Pilot) lastApplied(ctx context.Context, action, target string) *time.Time {
	var ms int64
	if err := p.DB.QueryRowContext(ctx, `SELECT coalesce(max(applied_at),0) FROM pilot_actions WHERE action=? AND target=? AND state IN ('done','verifying')`, action, target).Scan(&ms); err != nil || ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms)
	return &t
}

// --- updates.patch ---

type updateParams struct {
	ContainerID string `json:"containerId"`
	Tag         string `json:"tag"`
}

type runRef struct {
	RunID int64 `json:"runId"`
}

func applyUpdate(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in updateParams
	if err := a.param(&in); err != nil || in.ContainerID == "" {
		return nil, "", errors.New("the container is missing")
	}
	var run struct {
		ID int64 `json:"id"`
	}
	body := map[string]any{}
	if in.Tag != "" {
		body["tag"] = in.Tag
	}
	if err := p.call(ctx, []string{"update"}, "POST", "/api/v1/updates/"+esc(in.ContainerID)+"/apply", body, nil, &run); err != nil {
		return nil, "", err
	}
	return runRef{run.ID}, fmt.Sprintf("/updates/runs/%d", run.ID), nil
}

func afterUpdate(ctx context.Context, p *Pilot, a *Action) (any, string) {
	var in updateParams
	a.param(&in)
	return nil, "/updates/" + esc(in.ContainerID)
}

// verifyUpdate follows the update's own verification; a failed one has
// already gone back to the previous version.
func verifyUpdate(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var ref runRef
	if !a.memo(&ref) || ref.RunID == 0 {
		return false, "", nil
	}
	var run struct {
		State      string  `json:"state"`
		Diagnosis  *string `json:"diagnosis"`
		Superseded bool    `json:"superseded"`
	}
	if err := p.read(ctx, fmt.Sprintf("/api/v1/updates/runs/%d", ref.RunID), &run); err != nil {
		return true, "", nil
	}
	if run.Superseded {
		return false, "", fmt.Errorf("%w: the tag already points to another image", pilotgate.ErrSkipped)
	}
	switch run.State {
	case "succeeded":
		return false, "Updated and verified", nil
	case "failed", "reverted", "revert_failed":
		msg := "the update failed and went back to the previous version"
		if run.State == "revert_failed" {
			msg = "the update failed and could not go back"
		}
		if run.Diagnosis != nil && *run.Diagnosis != "" {
			msg += ": " + *run.Diagnosis
		}
		return false, "", errors.New(msg)
	}
	return true, "", nil
}

// --- runbooks.on_alert ---

type runbookParams struct {
	RunbookID string `json:"runbookId,omitempty"`
	Target    string `json:"target,omitempty"` // container id for the restart runbook
	// ContainerID is the alert's container, so Decide can honour its
	// farranest.pilot=off label.
	ContainerID string `json:"containerId,omitempty"`
	IncidentID  int64  `json:"incidentId"`
	// FindingID is what the house review found, when no incident is behind the
	// action.
	FindingID int64 `json:"findingId,omitempty"`
	MonitorID int64 `json:"monitorId"`
	// Unit on MachineID instead of a runbook: a systemd unit the vigilante
	// asked to restart (its incident's own service).
	MachineID int64  `json:"machineId,omitempty"`
	Unit      string `json:"unit,omitempty"`
	// TaskID runs a remedy instead (a Farranest task named remedio-*, manual
	// trigger) the vigilante asked for. It is judged by its own run, never
	// by the incident: dpkg may still be running, or the metric averaged
	// over minutes, when the incident is looked at.
	TaskID int64  `json:"taskId,omitempty"`
	Task   string `json:"task,omitempty"`
	// The other actions on an incident (hands.go): the Proxmox guest to start
	// ("qemu/101"), the update run to go back from, what to correct in the
	// incident's monitor.
	Guest string `json:"guest,omitempty"`
	RunID int64  `json:"runId,omitempty"`
	// Back is what RunID changed, for pilotgate.Refused.
	Back *pilotgate.Step `json:"back,omitempty"`
	Fix  *Fix            `json:"fix,omitempty"`
}

func applyRunbook(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in runbookParams
	if err := a.param(&in); err != nil || in.RunbookID == "" && in.Unit == "" && in.TaskID == 0 {
		return nil, "", errors.New("the runbook is missing")
	}
	var run struct {
		ID int64 `json:"id"`
	}
	h := in.headers(a)
	if in.TaskID != 0 {
		// Not a runbook route: no X-Farranest-Incident, the journal has it.
		if err := p.call(ctx, []string{"read", "restart"}, "POST", fmt.Sprintf("/api/v1/tasks/%d/run", in.TaskID), map[string]any{}, map[string]string{"Idempotency-Key": h["Idempotency-Key"]}, nil); err != nil {
			return nil, "", err
		}
		return in, "", nil
	}
	if in.Unit != "" {
		if err := p.call(ctx, []string{"restart"}, "POST", fmt.Sprintf("/api/v1/machines/%d/units/%s/restart", in.MachineID, esc(in.Unit)), map[string]any{}, h, nil); err != nil {
			return nil, "", err
		}
		return in, "", nil
	}
	body := map[string]any{}
	if in.Target != "" {
		body["target"] = in.Target
	}
	// "read" as well: the route and Runner.Run ask for it on top of the steps.
	if err := p.call(ctx, []string{"read", "restart"}, "POST", "/api/v1/runbooks/"+esc(in.RunbookID)+"/run", body, h, &run); err != nil {
		return nil, "", err
	}
	return in, fmt.Sprintf("/runbooks/runs/%d", run.ID), nil
}

// editParams is a change the vigilante prepared.
type editParams struct {
	runbookParams
	Edit appedit.Input `json:"edit"`
}

// editMemo is a change that was made: its entry in the audit log undoes it.
type editMemo struct {
	runbookParams
	AuditID int64 `json:"auditId,omitempty"`
}

func applyEdit(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in editParams
	if err := a.param(&in); err != nil || in.ContainerID == "" {
		return nil, "", errors.New("the change is missing")
	}
	h := in.headers(a)
	delete(h, "Idempotency-Key")
	h["X-Farranest-Pilot-Action"] = strconv.FormatInt(a.ID, 10)
	var e appedit.Edit
	if err := p.call(ctx, []string{"admin"}, "POST", "/api/v1/containers/"+esc(in.ContainerID)+"/files/content", in.Edit, h, &e); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == 409 {
			return nil, "", errors.New(ae.Msg) // how the change ended, in words for a person
		}
		return nil, "", err
	}
	memo := editMemo{runbookParams: in.runbookParams, AuditID: e.AuditID}
	if e.Status == appedit.Proposed {
		memo.AuditID = 0 // a pull request: a person merges it or closes it
	}
	return memo, "", nil
}

// undoEdit puts the file back as the button of the audit log does: with the
// app's check, and never over what someone changed later.
func undoEdit(ctx context.Context, p *Pilot, a *Action) error {
	var in editMemo
	if !a.memo(&in) || in.AuditID == 0 || p.Audit == nil {
		return ErrNotUndoable
	}
	undo := func() error { return p.Audit.Undo(ctx, in.AuditID, cmp.Or(audit.UndoneBy(ctx), Actor)) }
	err := undo()
	// Someone else is undoing it: how that ends is not known until the file is
	// back or the entry is free again. The status changes a moment after the
	// entry is taken and a moment before it is freed.
	for settled := 0; errors.Is(err, audit.ErrNotUndoable); err = undo() {
		st := p.editNow(ctx, in.AuditID).Status
		if st == appedit.Reverted {
			break
		}
		if st == appedit.Reverting {
			settled = 0
		} else if settled++; settled > 10 {
			return errors.New("an undo of this change was started and did not end")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if errors.Is(err, audit.ErrNotUndoable) {
		if by := p.Audit.WhoUndid(ctx, in.AuditID); by == Actor || by == appedit.System {
			return nil // its own check had put it back already
		}
		return errBack
	}
	return err
}

// editNow is how a change stands, by its entry in the audit log.
func (p *Pilot) editNow(ctx context.Context, auditID int64) (e appedit.Edit) {
	p.DB.QueryRowContext(ctx, `SELECT status, message FROM app_edits WHERE audit_id=?`, auditID).Scan(&e.Status, &e.Message)
	return e
}

// verifyEdit: the change's own check may go on after the API answered, and
// decides first.
func verifyEdit(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var in editMemo
	if a.memo(&in) && in.AuditID != 0 {
		switch e := p.editNow(ctx, in.AuditID); e.Status {
		case appedit.Restarting, appedit.Checking, appedit.Reverting:
			return true, "", nil
		case appedit.Reverted, appedit.RevertFailed:
			return false, "", errors.New(e.Message)
		}
	}
	return verifyRunbook(ctx, p, a)
}

func verifyRunbook(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var in runbookParams
	if !a.memo(&in) {
		return false, "", nil
	}
	if in.TaskID != 0 {
		return verifyRemedy(ctx, p, a, in)
	}
	return p.holds(ctx, in, appliedAt(p, a), answerBy)
}

// remedyDeadline: a remedy that has not ended this long after it started
// failed, so the verification doesn't wait for it for ever.
const remedyDeadline = 30 * time.Minute

// verifyRemedy looks at the run the remedy's task started after the action:
// done when it ends with code 0, failed when it ends otherwise or never ends.
func verifyRemedy(ctx context.Context, p *Pilot, a *Action, in runbookParams) (bool, string, error) {
	start := p.now()
	if a.AppliedAt != nil {
		start = *a.AppliedAt
	}
	var tasks []struct {
		ID    int64 `json:"id"`
		JobID int64 `json:"jobId"`
	}
	var job struct {
		Runs []struct {
			Start   int64  `json:"start"`
			Result  string `json:"result"`
			Message string `json:"message"`
		} `json:"runs"`
	}
	err := p.read(ctx, fmt.Sprintf("/api/v1/tasks?machine=%d", in.MachineID), &tasks)
	for _, t := range tasks {
		if err == nil && t.ID == in.TaskID && t.JobID != 0 {
			err = p.read(ctx, fmt.Sprintf("/api/v1/jobs/%d", t.JobID), &job)
		}
	}
	// The newest run that began after the action (a minute of slack for the
	// machine's clock).
	for i := len(job.Runs) - 1; err == nil && i >= 0; i-- {
		r := job.Runs[i]
		if r.Start < start.Add(-time.Minute).UnixMilli() {
			break
		}
		switch r.Result {
		case "ok":
			if p.monitor(ctx, in.MonitorID).Type == "job" {
				return false, "The remedy ended fine (code 0). The task's alert closes on its next run", nil
			}
			// What a remedy repairs is a metric averaged over minutes: it gets longer.
			return p.holds(ctx, in, start, giveUp)
		case "running":
		default:
			return false, "", fmt.Errorf("the remedy ended badly (%s): %s", r.Result, r.Message)
		}
		break
	}
	if p.now().Sub(start) > remedyDeadline {
		return false, "", errors.New("the remedy did not end well within 30 minutes")
	}
	return true, "", nil
}

type ctrRow struct {
	ID             string  `json:"id"`
	MachineID      int64   `json:"machineId"`
	Name           string  `json:"name"`
	State          string  `json:"state"`
	MonitorID      *int64  `json:"monitorId"`
	ComposeProject *string `json:"composeProject"`
	ComposeService *string `json:"composeService"`
}

func (p *Pilot) detectRunbooks(ctx context.Context) []pilotgate.Request {
	var list []Incident
	if err := p.read(ctx, "/api/v1/incidents", &list); err != nil {
		return nil
	}
	var open []Incident
	for _, in := range list {
		// Only fresh ones: an old open incident already had its chance.
		if in.EndedAt == nil && in.SuppressedBy == nil && p.now().Sub(in.StartedAt) < time.Hour {
			open = append(open, in)
		}
	}
	if len(open) == 0 {
		return nil
	}
	var cts []ctrRow
	p.read(ctx, "/api/v1/containers", &cts)
	var out []pilotgate.Request
	for _, in := range open {
		if p.Defer != nil && p.Defer(ctx, in.ID) {
			continue
		}
		for _, c := range cts {
			if c.MonitorID == nil || *c.MonitorID != in.MonitorID {
				continue
			}
			b, _ := json.Marshal(runbookParams{RunbookID: "restart", Target: c.ID, ContainerID: c.ID, IncidentID: in.ID, MonitorID: in.MonitorID})
			out = append(out, pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Target: fmt.Sprintf("incident:%d", in.ID),
				Title:  fmt.Sprintf("Restart %s because of the alert on %s", c.Name, in.MonitorName),
				Reason: fmt.Sprintf("“%s” has been down since %s and its container is %s", in.MonitorName, in.StartedAt.In(p.loc()).Format("15:04"), c.Name),
				Source: "rule", Params: b})
		}
	}
	return out
}

// --- monitors.archive ---

// archiveParams names a service (with its checks) or, for a container
// monitor that belongs to no service, the monitor alone.
type archiveParams struct {
	ServiceID int64  `json:"serviceId,omitempty"`
	MonitorID int64  `json:"monitorId,omitempty"`
	Name      string `json:"name"`
	// Ref is what it was archived for missing: a container (name or compose
	// project/service) or a proxy route's host. If it comes back,
	// RestoreReturned unarchives. Empty for every other archive.
	Ref string `json:"ref,omitempty"`
}

func (in archiveParams) path(verb string) string {
	if in.MonitorID != 0 {
		return fmt.Sprintf("/api/v1/monitors/%d/%s", in.MonitorID, verb)
	}
	return fmt.Sprintf("/api/v1/services/%d/%s", in.ServiceID, verb)
}

func applyArchive(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in archiveParams
	if err := a.param(&in); err != nil || in.ServiceID == 0 && in.MonitorID == 0 {
		return nil, "", errors.New("the service is missing")
	}
	if err := p.call(ctx, []string{"admin"}, "POST", in.path("archive"), nil, nil, nil); err != nil {
		return nil, "", err
	}
	if in.MonitorID != 0 {
		return in, "/uptime?f=archived", nil
	}
	return in, "/settings/services", nil
}

func undoArchive(ctx context.Context, p *Pilot, a *Action) error {
	var in archiveParams
	if !a.memo(&in) {
		return ErrNotUndoable
	}
	return p.call(ctx, []string{"admin"}, "POST", in.path("unarchive"), nil, nil, nil)
}

// detectGone archives what its source no longer has, GoneAfter after it went.
//   - A removed container: its monitor is retired (Docker no longer knows it)
//     and stays quiet; then the service and its checks are archived, or the
//     monitor alone when it belongs to no service. This holds for a service
//     found by its proxy route too: the app is its container. An app that
//     is still in its compose file is only stopped (docker compose down): it
//     stays, retired and quiet, until it comes back or leaves the compose.
//   - A route gone from the proxy, or a Docker service without a container
//     monitor: archived once its source stopped reporting it. A source that
//     reports nothing at all (Docker unreachable, proxy down) is skipped:
//     that's an outage, not services that left.
//
// Everything archived here keeps in Ref what has to come back for
// RestoreReturned to unarchive it. It also records whether something is
// missing but not for long enough yet, so the loop looks again soon.
func (p *Pilot) detectGone(ctx context.Context) []pilotgate.Request {
	var svcs []svcRow
	if err := p.read(ctx, "/api/v1/services", &svcs); err != nil {
		return nil
	}
	var mons []monRow
	if err := p.read(ctx, "/api/v1/monitors?all=1", &mons); err != nil {
		return nil
	}
	ctrMon := map[int64]monRow{} // service → its container monitor
	for _, m := range mons {
		if m.ServiceID != nil && m.Type == "docker" {
			ctrMon[*m.ServiceID] = m
		}
	}
	names := p.containerRefs(ctx)
	if p.containersCut(ctx) {
		names = nil // a container that is not listed may still exist
	}
	hosts := p.proxyHosts()
	now := p.now()
	p.rememberComposes(ctx, mons)
	var out []pilotgate.Request
	waiting := false
	propose := func(params archiveParams, target, title, reason string) {
		b, _ := json.Marshal(params)
		out = append(out, pilotgate.Request{Action: pilotgate.MonitorsArchive, Target: target, Title: title,
			Reason: reason, Source: "rule", Params: b})
	}
	ctrReason := func(m monRow, since time.Time) string {
		return fmt.Sprintf("Container “%s” has been gone since %s (%s ago). It is archived and can be unarchived",
			m.Target, since.In(p.loc()).Format(stamp), humanSince(now.Sub(since)))
	}
	for _, s := range svcs {
		key := fmt.Sprintf("missing:%d", s.ID)
		if m, ok := ctrMon[s.ID]; ok {
			if m.ConfigKey != "" {
				continue // the file still asks for this check
			}
			p.DB.ExecContext(ctx, `DELETE FROM pilot_state WHERE key=?`, key)
			since, gone, wait := p.containerGone(ctx, m, names, now)
			waiting = waiting || wait
			if gone && !p.stopped(ctx, m) {
				propose(archiveParams{ServiceID: s.ID, Name: s.Name, Ref: m.Target}, fmt.Sprintf("service:%d", s.ID), fmt.Sprintf("Archive %s and its checks", s.Name),
					ctrReason(m, since))
			}
			continue
		}
		var present, known bool
		switch s.Source {
		case "docker":
			known, present = len(names) > 0, names[s.SourceRef]
		case discovery.ProxySource:
			known, present = len(hosts) > 0, hosts[strings.ToLower(s.SourceRef)]
		}
		if !known {
			continue
		}
		if present {
			p.DB.ExecContext(ctx, `DELETE FROM pilot_state WHERE key=?`, key)
			continue
		}
		first := p.stateTime(ctx, key)
		if first == nil {
			p.putState(ctx, key, now.Format(time.RFC3339))
			waiting = true
			continue
		}
		if !Gone(*first, now) {
			waiting = true
			continue
		}
		reason := "Docker has not listed container “%s” since %s. It is archived and can be unarchived"
		if s.Source == discovery.ProxySource {
			reason = "The proxy has not had route “%s” since %s. It is archived and can be unarchived"
		}
		propose(archiveParams{ServiceID: s.ID, Name: s.Name, Ref: s.SourceRef}, fmt.Sprintf("service:%d", s.ID), fmt.Sprintf("Archive %s and its checks", s.Name),
			fmt.Sprintf(reason, s.SourceRef, first.In(p.loc()).Format(stamp)))
	}
	// Container monitors Farranest added on its own, without a service.
	for _, m := range mons {
		if m.Type != "docker" || m.ServiceID != nil || m.ConfigKey != "" {
			continue
		}
		since, gone, wait := p.containerGone(ctx, m, names, now)
		waiting = waiting || wait
		if gone && !p.stopped(ctx, m) {
			propose(archiveParams{MonitorID: m.ID, Name: m.Name, Ref: m.Target}, fmt.Sprintf("monitor:%d", m.ID), fmt.Sprintf("Archive %s", m.Name),
				ctrReason(m, since))
		}
	}
	p.goneWaiting.Store(waiting)
	return out
}

func (p *Pilot) proxyHosts() map[string]bool {
	if p.ProxyHosts == nil {
		return nil
	}
	return p.ProxyHosts()
}

// containerRefs are the containers Docker has now, by name and by compose
// project/service: what a service's sourceRef or a monitor's target names.
func (p *Pilot) containerRefs(ctx context.Context) map[string]bool {
	var cts []ctrRow
	p.read(ctx, "/api/v1/containers", &cts)
	names := map[string]bool{}
	for _, c := range cts {
		names[c.Name] = true
		if c.ComposeProject != nil && c.ComposeService != nil {
			names[*c.ComposeProject+"/"+*c.ComposeService] = true
		}
	}
	return names
}

// containersCut: some machine reports more containers than Farranest keeps.
func (p *Pilot) containersCut(ctx context.Context) bool {
	var ms []struct {
		Truncated []string `json:"truncated"`
	}
	p.read(ctx, "/api/v1/machines", &ms)
	for _, m := range ms {
		if slices.Contains(m.Truncated, "containers") {
			return true
		}
	}
	return false
}

// RestoreReturned unarchives what the pilot archived because its container
// or route no longer existed, once it exists again (an app taken down for
// longer than the margin and brought back). The monitors
// come back with the state they had, retired: their next check says what is
// true now, so a container that comes back stopped is an outage like any
// other, and one that runs comes back up without a recovery notice. Only the
// pilot's latest archive of a target counts, and only while the latest
// archive or unarchive of that target in the audit is that one (Farranest's): what
// a person archived, or the pilot archived for another reason, stays as it is.
func (p *Pilot) RestoreReturned(ctx context.Context) {
	p.restoreMu.Lock()
	defer p.restoreMu.Unlock()
	rows, err := p.DB.QueryContext(ctx, `SELECT id, target, coalesce(params,'') FROM pilot_actions
		WHERE id IN (SELECT max(id) FROM pilot_actions WHERE action=? GROUP BY target) AND state='done'`, pilotgate.MonitorsArchive)
	if err != nil {
		return
	}
	type archived struct {
		id     int64
		target string
		in     archiveParams
	}
	var list []archived
	for rows.Next() {
		var a archived
		var params string
		if rows.Scan(&a.id, &a.target, &params) == nil && json.Unmarshal([]byte(params), &a.in) == nil && a.in.Ref != "" {
			list = append(list, a)
		}
	}
	rows.Close()
	if len(list) == 0 {
		return
	}
	names := p.containerRefs(ctx)
	hosts := p.proxyHosts()
	for _, a := range list {
		if !names[a.in.Ref] && !hosts[strings.ToLower(a.in.Ref)] || !p.lastArchivedByFarranest(ctx, a.target) ||
			p.HandsOff.Touched(ctx, handsoff.Action(a.target, nil)) != nil {
			continue
		}
		if err := p.call(ctx, []string{"admin"}, "POST", a.in.path("unarchive"), nil, nil, nil); err != nil {
			p.log().Warn("pilot: could not unarchive what came back", "target", a.target, "err", err)
			continue
		}
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET note=? WHERE id=?`, "Unarchived on its own: it came back", a.id)
		if p.Audit != nil {
			p.Audit.Record(ctx, "system", "pilot.restore", a.target, fmt.Sprintf("“%s” unarchived: “%s” came back. The pilot had archived it because it no longer existed", a.in.Name, a.in.Ref), nil)
		}
		p.publish(map[string]any{"id": a.id})
	}
}

// lastArchivedByFarranest: the target's latest archive or unarchive in the audit
// is an archive by Farranest, so it is still archived and no person has had a say since.
func (p *Pilot) lastArchivedByFarranest(ctx context.Context, target string) bool {
	var actor, action string
	p.DB.QueryRowContext(ctx, `SELECT actor, action FROM audit WHERE target=? AND action IN ('service.archive','service.unarchive','monitor.archive','monitor.unarchive') ORDER BY id DESC LIMIT 1`, target).Scan(&actor, &action)
	return actor == "system" && strings.HasSuffix(action, ".archive")
}

// containerGone says a container monitor's container has been gone long
// enough to archive (GoneAfter), and since when; waiting
// says it is gone but not for long enough yet. Gone is retired;
// a paused monitor is never checked and never retires, so for it gone is
// missing from Docker's list (names), counted from the first time the pilot
// saw it so (kept in pilot_state, it survives a restart). A container that
// exists, even stopped, is left alone, and so is the pause.
func (p *Pilot) containerGone(ctx context.Context, m monRow, names map[string]bool, now time.Time) (since time.Time, gone, waiting bool) {
	if m.ArchivedAt != nil {
		return since, false, false
	}
	missingKey := fmt.Sprintf("paused-missing:%d", m.ID)
	switch {
	case len(names) > 0 && names[m.Target]:
		if m.Paused {
			p.DB.ExecContext(ctx, `DELETE FROM pilot_state WHERE key=?`, missingKey)
		}
		// Docker has it again; its monitor says so at its next check.
		return since, false, false
	case m.Status == "retired" && m.StatusSince != nil:
		since = *m.StatusSince
	case m.Paused && len(names) > 0:
		first := p.stateTime(ctx, missingKey)
		if first == nil {
			p.putState(ctx, missingKey, now.Format(time.RFC3339))
			return since, false, true
		}
		since = *first
	default:
		return since, false, false
	}
	if !Gone(since, now) {
		return since, false, true
	}
	return since, true, false
}

// stamp is how the pilot's reasons write a moment: the same in both languages.
const stamp = "2006-01-02 15:04"

func humanSince(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// DetectGone is Detect for detectGone alone, for the loop's quick pass.
func (p *Pilot) DetectGone(ctx context.Context) {
	p.RestoreReturned(ctx)
	for _, r := range p.detectGone(ctx) {
		p.Submit(ctx, r)
	}
}

// Detect runs every detector and submits what it proposes. It returns how
// many proposals it made.
func (p *Pilot) Detect(ctx context.Context) int { return p.detect(ctx, false) }

// detect is Detect; person: someone asked for it, so the AI does not wait for
// its time of day.
func (p *Pilot) detect(ctx context.Context, person bool) int {
	// First, before detectGone could see the returned container's monitor still retired.
	p.RestoreReturned(ctx)
	n := 0
	ai := p.aiRound(ctx, person)
	names := func(ctx context.Context) []pilotgate.Request { return p.detectNames(ctx, ai) }
	classify := func(ctx context.Context) []pilotgate.Request { return p.detectClassify(ctx, ai) }
	for _, d := range []func(context.Context) []pilotgate.Request{p.detectRunbooks, names, classify, p.detectTune, p.detectGone} {
		for _, r := range d(ctx) {
			if dec := p.Submit(ctx, r); dec.ID != 0 && dec.Mode != pilotgate.Never {
				n++
			}
		}
	}
	ai.end(ctx)
	// Last: what an alert needs goes first.
	p.purgeArchived(ctx)
	return n
}
