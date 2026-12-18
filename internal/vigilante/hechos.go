package vigilante

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/perfiles"
)

// What the model gets besides get_incident, by kind of incident: what it
// would otherwise have to ask for (or, as the diagnoses show, not look at).

// monitor is what the incident's monitor is about (monitors.config).
type monitor struct {
	typ, target, metric string
	machineID           int64
	above               float64
}

func (v *Vigilante) monitorOf(ctx context.Context, id int64) (m monitor) {
	var mid, above any
	v.DB.QueryRowContext(ctx, `SELECT coalesce(json_extract(config,'$.type'),''), coalesce(json_extract(config,'$.target'),''), coalesce(json_extract(config,'$.metric'),''),
		json_extract(config,'$.machineId'), json_extract(config,'$.above') FROM monitors WHERE id=?`, id).Scan(&m.typ, &m.target, &m.metric, &mid, &above)
	if f, ok := mid.(int64); ok {
		m.machineID = f
	}
	switch f := above.(type) {
	case float64:
		m.above = f
	case int64:
		m.above = float64(f)
	}
	return m
}

// detail is what Farranest reads about one incident: the container's state, the
// last runs of a task, or what the machine's consumption looks like.
func (v *Vigilante) detail(ctx context.Context, in *incident, cts []ctr) string {
	switch {
	case in.container != nil:
		c := in.container
		health := "sin healthcheck"
		if c.Health != nil {
			health = "healthcheck " + *c.Health
		}
		return fmt.Sprintf("  Contenedor %s: %s, %s, %d reinicios, último código de salida %d.\n", c.ID, c.State, health, c.RestartCount, c.ExitCode)
	case in.mon.typ == "job":
		return v.jobDetail(ctx, in)
	case in.mon.typ == "threshold" && in.mon.machineID != 0:
		return v.machineDetail(ctx, in.mon, cts)
	}
	return ""
}

type jobView struct {
	Title, Task, MachineName string
	Last, LastOK             *struct {
		Start   int64
		Result  string
		Message string
	}
}

func (v *Vigilante) jobDetail(ctx context.Context, in *incident) string {
	var j jobView
	if v.get(ctx, "/api/v1/jobs/"+url.PathEscape(in.mon.target), &j) != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  Tarea «%s» de la máquina %s", j.Title, j.MachineName)
	if j.Task != "" {
		fmt.Fprintf(&b, " (tarea de Farranest «%s»)", j.Task)
	}
	b.WriteString(".\n")
	if l := j.Last; l != nil {
		fmt.Fprintf(&b, "  Última ejecución: empezó %s, resultado %s", at(l.Start), l.Result)
		if l.Result != "ok" && l.Message != "" {
			b.WriteString(", motivo: " + chat.Wrap("motivo", clip(l.Message, 300)))
		}
		b.WriteString(".\n")
	}
	if j.LastOK != nil {
		fmt.Fprintf(&b, "  Última ejecución buena: %s.\n", at(j.LastOK.Start))
	} else {
		b.WriteString("  Ninguna ejecución buena en los últimos 30 días.\n")
	}
	var logs struct {
		Lines []struct{ Line string } `json:"lines"`
	}
	if v.get(ctx, "/api/v1/jobs/"+url.PathEscape(in.mon.target)+"/logs?lines=60", &logs) == nil && len(logs.Lines) > 0 {
		var ls []string
		for _, l := range logs.Lines {
			ls = append(ls, clip(l.Line, 300))
		}
		b.WriteString("  Cola del registro de la tarea:\n" + chat.Wrap("registro de la tarea", strings.Join(ls, "\n")) + "\n")
	}
	return b.String()
}

func at(ms int64) string { return time.UnixMilli(ms).In(time.Local).Format("02/01 15:04") }

func (v *Vigilante) machineDetail(ctx context.Context, m monitor, cts []ctr) string {
	var b strings.Builder
	// The metrics the series has under the same name.
	if key := m.metric; slices.Contains([]string{"cpu", "mem", "swap", "cpuTemp"}, key) {
		var s struct {
			Points []struct {
				V map[string]*float64 `json:"v"`
			} `json:"points"`
		}
		if v.get(ctx, fmt.Sprintf("/api/v1/machines/%d/metrics?range=24h&metrics=%s", m.machineID, key), &s) == nil {
			var xs []float64
			for _, p := range s.Points {
				if x := p.V[key]; x != nil {
					xs = append(xs, *x)
				}
			}
			if len(xs) > 0 {
				sum, over := 0.0, 0
				for _, x := range xs {
					sum += x
					if m.above > 0 && x > m.above {
						over++
					}
				}
				fmt.Fprintf(&b, "  %s de la máquina %d en las últimas 24 h: mín %.0f, media %.0f, máx %.0f, ahora %.0f", key, m.machineID, slices.Min(xs), sum/float64(len(xs)), slices.Max(xs), xs[len(xs)-1])
				if m.above > 0 {
					fmt.Fprintf(&b, "; por encima de %.0f el %d %% del tiempo", m.above, over*100/len(xs))
				}
				b.WriteString(".\n")
			}
		}
	}
	var here []ctr
	for _, c := range cts {
		if c.MachineID == m.machineID && c.MemBytes != nil {
			here = append(here, c)
		}
	}
	if len(here) == 0 {
		b.WriteString("  Farranest no ve qué consume en esa máquina (ni contenedores ni las VMs que aloje): la causa es desconocida salvo que la encuentres con las herramientas.\n")
		return b.String()
	}
	slices.SortFunc(here, func(a, b ctr) int { return int(*b.MemBytes>>20) - int(*a.MemBytes>>20) })
	b.WriteString("  Contenedores que más memoria usan en esa máquina:")
	for _, c := range here[:min(len(here), 5)] {
		fmt.Fprintf(&b, " %s %d MB", c.Name, *c.MemBytes>>20)
		if c.CPUPct != nil {
			fmt.Fprintf(&b, " (CPU %.0f %%)", *c.CPUPct)
		}
		b.WriteString(";")
	}
	b.WriteString("\n")
	return b.String()
}

// reuseFor is how long a diagnosis of a monitor answers its next incident.
const reuseFor = 6 * time.Hour

// history is the monitor's last incidents with what was diagnosed and done
// then, and whether it worked: what a person who knew the homelab would
// remember.
func (v *Vigilante) history(ctx context.Context, in *incident) string {
	rows, err := v.DB.QueryContext(ctx, `SELECT i.started_at, coalesce(d.summary,''), coalesce(d.action,''), coalesce(a.state,''), coalesce(a.result,'')
		FROM incidents i LEFT JOIN incident_diagnoses d ON d.incident_id=i.id AND d.kind=? AND d.state='done'
		LEFT JOIN pilot_actions a ON a.id=d.action_id
		WHERE i.monitor_id=? AND i.id<? ORDER BY i.id DESC LIMIT 5`, kindFirst, in.MonitorID, in.ID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var ls []string
	for rows.Next() {
		var ms int64
		var summary, action, state, result string
		if rows.Scan(&ms, &summary, &action, &state, &result) != nil {
			continue
		}
		l := at(ms) + ": " + orNone(summary, "sin diagnóstico")
		if action != "" {
			l += ". Acción: " + action
			switch state {
			case "done":
				l += " (arregló la incidencia)"
			case "failed":
				l += " (no la arregló: " + result + ")"
			case "":
			default:
				l += " (" + state + ")"
			}
		}
		ls = append(ls, l)
	}
	if len(ls) == 0 {
		return ""
	}
	return "  Las últimas incidencias de este monitor, de la más reciente a la más antigua:\n" + chat.Wrap("historial del monitor", strings.Join(ls, "\n")) + "\n"
}

func orNone(s, none string) string {
	if s == "" {
		return none
	}
	return s
}

// reusable is the answer to give back, in the contract's JSON, when the
// group is one incident whose monitor was diagnosed less than reuseFor ago
// without asking for any action and nothing changed on its machine since:
// the model would say the same. A reused diagnosis is never the base of
// another, so a long incident is diagnosed again every reuseFor.
func (v *Vigilante) reusable(ctx context.Context, incs []*incident) string {
	if len(incs) != 1 {
		return ""
	}
	var at int64
	var summary, body string
	if v.DB.QueryRowContext(ctx, `SELECT d.at, d.summary, d.body FROM incident_diagnoses d JOIN incidents i ON i.id=d.incident_id
		WHERE i.monitor_id=? AND i.id<>? AND d.kind=? AND d.state='done' AND d.action='' AND d.model<>? AND d.at>?
		ORDER BY d.at DESC LIMIT 1`, incs[0].MonitorID, incs[0].ID, kindFirst, perfiles.Reused, v.now().Add(-reuseFor).UnixMilli()).Scan(&at, &summary, &body) != nil {
		return ""
	}
	// Only the changes of the incident's own machine: the LAN's devices
	// flap every few minutes and would never let a diagnosis be reused.
	m := incs[0].machineID(v.LocalMachine)
	if m == 0 {
		return ""
	}
	var changed int
	v.DB.QueryRowContext(ctx, `SELECT count(*) FROM homelab_changes WHERE at>? AND (node_id=? OR node_id LIKE ? OR node_id LIKE ?)`,
		at, fmt.Sprintf("machine:%d", m), fmt.Sprintf("ctr:%d:%%", m), fmt.Sprintf("unit:%d:%%", m)).Scan(&changed)
	if changed > 0 {
		return ""
	}
	var b struct {
		Cause          string   `json:"cause"`
		Confidence     string   `json:"confidence"`
		Evidence       []string `json:"evidence"`
		Recommendation string   `json:"recommendation"`
	}
	json.Unmarshal([]byte(body), &b)
	out, _ := json.Marshal(Diagnosis{Summary: fmt.Sprintf("igual que a las %s: %s", time.UnixMilli(at).In(time.Local).Format("15:04"), summary),
		Cause: b.Cause, Confidence: b.Confidence, Evidence: b.Evidence, Recommendation: b.Recommendation})
	return string(out)
}
