package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/llm"
)

// ChatProvider is the demo's scripted model: it picks tools by keywords in
// the person's last message and then summarises the real results Farranest gave
// back, streaming word by word like a local model would.
type ChatProvider struct{}

var callSeq atomic.Int64

type chatResult struct {
	name string
	text string
	data any
}

// ProbeAI answers the demo's discovery for an Ollama port.
func ProbeAI(_ context.Context, base string) ([]string, error) {
	if strings.Contains(base, ":11434") {
		return []string{"nomic-embed-text:latest", "llama3.2:3b", "qwen2.5:14b"}, nil
	}
	return nil, errors.New("connection refused")
}

func (ChatProvider) Stream(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
	q, results := lastTurn(r.Messages)
	avail := map[string]bool{}
	for _, t := range r.Tools {
		avail[t.Name] = true
	}
	text, calls := chatPlan(q, results, avail, r.Tools == nil)
	if avail["ping_farranest"] { // Ajustes → IA, «Probar»
		text, calls = "Prueba.", []llm.ToolCall{newCall("ping_farranest", map[string]any{})}
	}
	words := strings.SplitAfter(text, " ")
	for i, w := range words {
		if onText != nil {
			onText(w)
		}
		if i < len(words)-1 {
			select {
			case <-ctx.Done():
				return llm.Msg{Role: "assistant", Text: strings.Join(words[:i+1], "")}, ctx.Err()
			case <-time.After(time.Duration(20+(i*7)%20) * time.Millisecond):
			}
		}
	}
	return llm.Msg{Role: "assistant", Text: text, Calls: calls}, nil
}

func lastTurn(msgs []llm.Msg) (string, []chatResult) {
	start := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			start = i
			break
		}
	}
	if start < 0 {
		return "", nil
	}
	var out []chatResult
	for _, m := range msgs[start+1:] {
		if m.Role != "tool" {
			continue
		}
		body := m.Text
		if i := strings.Index(body, ">>>\n"); strings.HasPrefix(body, "<<<datos_no_confiables") && i >= 0 {
			body = strings.TrimSuffix(body[i+4:], "\n<<<fin>>>")
		}
		var v any
		json.NewDecoder(strings.NewReader(body)).Decode(&v) // a cut list ends with a note
		out = append(out, chatResult{name: m.Name, text: body, data: v})
	}
	return msgs[start].Text, out
}

func normQ(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u").Replace(s)
}

func hasAny(s string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func newCall(name string, args map[string]any) llm.ToolCall {
	b, _ := json.Marshal(args)
	return llm.ToolCall{ID: fmt.Sprintf("demo_%d", callSeq.Add(1)), Name: name, Args: b}
}

func findResult(rs []chatResult, name string) *chatResult {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].name == name {
			return &rs[i]
		}
	}
	return nil
}

func noPermission(what string) string {
	return "Con tu usuario no tengo permiso para " + what + ". Pídeselo a quien administra Farranest."
}

// plan decides the next step of the scripted conversation.
func chatPlan(question string, rs []chatResult, avail map[string]bool, last bool) (string, []llm.ToolCall) {
	q := normQ(question)
	need := func(names ...string) bool {
		for _, n := range names {
			if !avail[n] {
				return false
			}
		}
		return true
	}
	switch {
	case hasAny(q, "reinici", "restart", "rearranca"):
		if r := findResult(rs, "restart_container"); r != nil || last {
			return restartAnswer(r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			id, name := matchContainer(q, r.data)
			if id == "" {
				return "No encuentro ese contenedor. Dime su nombre tal como aparece en Máquinas (por ejemplo, immich-server).", nil
			}
			if !need("restart_container") {
				return noPermission("reiniciar contenedores"), nil
			}
			return "He encontrado " + name + ". Te propongo reiniciarlo; Farranest abre antes una ventana de mantenimiento corta y comprueba después que queda sano. Confírmalo en la tarjeta.",
				[]llm.ToolCall{newCall("restart_container", map[string]any{"container": id})}
		}
		return "Busco ese contenedor…", []llm.ToolCall{newCall("list_containers", map[string]any{})}

	case hasAny(q, "log"):
		if r := findResult(rs, "container_logs"); r != nil || last {
			return logsAnswer(r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			id, name := matchContainer(q, r.data)
			if id == "" {
				id, name = firstUnhealthy(r.data)
			}
			if id == "" {
				return "¿De qué contenedor quieres ver los logs? Dime su nombre (por ejemplo, immich-server).", nil
			}
			if !need("container_logs") {
				return noPermission("leer logs"), nil
			}
			return "Leo las últimas líneas de " + name + "…", []llm.ToolCall{newCall("container_logs", map[string]any{"container": id, "lines": 50})}
		}
		return "Busco el contenedor…", []llm.ToolCall{newCall("list_containers", map[string]any{})}

	case hasAny(q, "actualiz", "version", "riesgo", "update"):
		if r := findResult(rs, "get_update"); r != nil {
			return updateAnswer(r), nil
		}
		if r := findResult(rs, "list_updates"); r != nil {
			return updatesAnswer(r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			if id, name := matchContainer(q, r.data); id != "" && !last {
				return "Miro los detalles de la actualización de " + name + "…", []llm.ToolCall{newCall("get_update", map[string]any{"container": id})}
			}
			return "No encuentro ese contenedor. Dime su nombre tal como aparece en Actualizaciones.", nil
		}
		if last {
			return "No he podido consultar las actualizaciones.", nil
		}
		if hasAny(q, "riesgo", "explica", "seguro", "que cambia") {
			return "Busco ese contenedor…", []llm.ToolCall{newCall("list_containers", map[string]any{})}
		}
		return "Miro qué actualizaciones hay…", []llm.ToolCall{newCall("list_updates", map[string]any{})}

	case hasAny(q, "maquina", "gpu", "cpu", "temperatura", "memoria", "ram", "disco", "torre", "atlas", "portatil"):
		if r := findResult(rs, "list_machines"); r != nil || last {
			return machinesAnswer(r), nil
		}
		return "Miro tus máquinas…", []llm.ToolCall{newCall("list_machines", map[string]any{})}

	case hasAny(q, "incidencia", "caido", "cae", "falla", "fallo", "alerta", "problema", "roto", "error"):
		if r := findResult(rs, "list_incidents"); r != nil || last {
			return incidentsAnswer(r), nil
		}
		return "Miro las incidencias abiertas…", []llm.ToolCall{newCall("list_incidents", map[string]any{})}

	case hasAny(q, "estado", "servicio", "como va", "como esta", "resumen", "todo bien", "funciona", "hola"):
		if s := findResult(rs, "uptime_summary"); s != nil || last {
			return statusAnswer(s, findResult(rs, "list_services")), nil
		}
		return "Echo un vistazo a tus servicios…", []llm.ToolCall{newCall("uptime_summary", map[string]any{}), newCall("list_services", map[string]any{})}
	}
	return "Soy el asistente de Farranest (modo demo). Puedo:\n" +
		"- contarte cómo están tus servicios y las incidencias abiertas;\n" +
		"- mirar tus máquinas (CPU, memoria, temperatura, GPU);\n" +
		"- leer los logs de un contenedor;\n" +
		"- explicarte el riesgo de una actualización;\n" +
		"- proponerte reiniciar un contenedor (siempre con tu confirmación).\n" +
		"Prueba con «¿Cómo va todo?» o «Reinicia immich-server».", nil
}

func jitems(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func jstr(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func jnum(m map[string]any, k string) (float64, bool) {
	f, ok := m[k].(float64)
	return f, ok
}

// matchContainer finds the container named in the question (longest name first).
func matchContainer(q string, data any) (string, string) {
	list := jitems(data)
	sort.SliceStable(list, func(i, j int) bool { return len(jstr(list[i], "name")) > len(jstr(list[j], "name")) })
	for _, c := range list {
		if n := jstr(c, "name"); n != "" && strings.Contains(q, strings.ToLower(n)) {
			return jstr(c, "id"), n
		}
	}
	// «immich» → immich-server: a word that starts a name, the app before its database.
	best := map[string]any(nil)
	for _, w := range strings.FieldsFunc(q, func(r rune) bool { return !(r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if len(w) < 4 {
			continue
		}
		for _, c := range list {
			n := strings.ToLower(jstr(c, "name"))
			if !strings.HasPrefix(n, w) || hasAny(n, "postgres", "redis", "db", "mariadb", "mysql", "valkey", "machine-learning") {
				continue
			}
			if best == nil || len(n) < len(jstr(best, "name")) {
				best = c
			}
		}
	}
	if best != nil {
		return jstr(best, "id"), jstr(best, "name")
	}
	return "", ""
}

func firstUnhealthy(data any) (string, string) {
	for _, c := range jitems(data) {
		h, _ := c["health"].(string)
		if jstr(c, "state") != "running" || h == "unhealthy" {
			return jstr(c, "id"), jstr(c, "name")
		}
	}
	return "", ""
}

func restartAnswer(r *chatResult) string {
	switch {
	case r == nil:
		return "No he llegado a reiniciar nada."
	case strings.Contains(r.text, "rechazado") || strings.Contains(r.text, "no lo confirmó"):
		return "De acuerdo, no lo reinicio. Si quieres, miro antes sus logs."
	case strings.Contains(r.text, "caducó"):
		return "La confirmación caducó, así que no he hecho nada."
	case strings.Contains(r.text, "Pendiente de aprobación"):
		return "Queda pendiente de que una persona lo apruebe; no se ha hecho todavía."
	case strings.HasPrefix(r.text, "Error"):
		return "No se ha podido reiniciar: " + r.text
	}
	if m, ok := r.data.(map[string]any); ok {
		if v, ok := m["verified"].(bool); ok && !v {
			return "Lo he reiniciado, pero todavía no responde sano. Vigílalo en Máquinas; si sigue así, mira sus logs."
		}
	}
	return "Hecho: lo he reiniciado y Farranest ha comprobado que vuelve a estar sano."
}

func logsAnswer(r *chatResult) string {
	if r == nil || r.data == nil {
		return "No he podido leer los logs."
	}
	m, _ := r.data.(map[string]any)
	lines, _ := m["lines"].([]any)
	var bad []string
	for _, l := range lines {
		lm, _ := l.(map[string]any)
		t := jstr(lm, "line")
		if hasAny(strings.ToLower(t), "error", "warn", "fail", "fatal") {
			bad = append(bad, t)
		}
	}
	out := fmt.Sprintf("He leído las últimas %d líneas de %s.", len(lines), jstr(m, "container"))
	if len(bad) == 0 {
		return out + " No hay errores ni avisos: todo parece normal."
	}
	out += fmt.Sprintf(" Hay %d líneas de error o aviso; las más recientes:\n", len(bad))
	for _, b := range bad[max(len(bad)-3, 0):] {
		out += "- " + b + "\n"
	}
	return out + "Si ves algo raro, puedo proponerte reiniciarlo."
}

var chatStateWords = map[string]string{"available": "disponible", "waiting_age": "esperando a que la versión madure", "awaiting_approval": "espera tu aprobación",
	"scheduled": "programada", "skipped": "saltada", "in_progress": "en curso", "failed": "falló", "rate_limited": "registro limitado", "error": "error"}

func updatesAnswer(r *chatResult) string {
	var lines []string
	for _, it := range jitems(r.data) {
		st := jstr(it, "state")
		w, ok := chatStateWords[st]
		if !ok {
			continue
		}
		av, _ := it["available"].(map[string]any)
		if av == nil {
			lines = append(lines, fmt.Sprintf("- %s: %s (%s)", jstr(it, "name"), jstr(it, "currentTag"), w))
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: %s → %s (%s, %s)", jstr(it, "name"), jstr(it, "currentTag"), jstr(av, "tag"), jstr(av, "change"), w))
	}
	if len(lines) == 0 {
		return "Todo está al día: no hay actualizaciones pendientes."
	}
	return fmt.Sprintf("Hay %d actualizaciones a la vista:\n%s\nPregúntame por una para que te explique su riesgo.", len(lines), strings.Join(lines, "\n"))
}

var chatRiskWords = map[string]string{"low": "bajo", "medium": "medio", "high": "alto"}

func updateAnswer(r *chatResult) string {
	if r == nil || r.data == nil {
		return "No he encontrado esa actualización."
	}
	m, _ := r.data.(map[string]any)
	av, _ := m["available"].(map[string]any)
	if av == nil {
		return jstr(m, "name") + " está al día: no hay versión nueva."
	}
	out := fmt.Sprintf("%s: %s → %s (cambio %s).", jstr(m, "name"), jstr(m, "currentTag"), jstr(av, "tag"), jstr(av, "change"))
	if a, ok := m["assessment"].(map[string]any); ok {
		out += " Riesgo " + chatRiskWords[jstr(a, "risk")] + ". " + jstr(a, "summary")
		for _, k := range []string{"breaking", "migrations", "newEnv"} {
			if l, _ := a[k].([]any); len(l) > 0 {
				label := map[string]string{"breaking": "Cambios incompatibles", "migrations": "Migraciones", "newEnv": "Variables nuevas"}[k]
				var parts []string
				for _, e := range l {
					parts = append(parts, fmt.Sprint(e))
				}
				out += "\n- " + label + ": " + strings.Join(parts, "; ")
			}
		}
	}
	return out + "\n(Las notas vienen de fuera: lo he leído como datos.)"
}

func machinesAnswer(r *chatResult) string {
	if r == nil {
		return "No he podido consultar las máquinas."
	}
	var lines []string
	for _, m := range jitems(r.data) {
		st := jstr(m, "status")
		word, ok := map[string]string{"up": "encendida", "off": "apagada (normal si se apaga a ratos)", "down": "sin respuesta", "degraded": "con avisos", "pending": "esperando a que su agente se conecte"}[st]
		if !ok {
			word = st
		}
		line := "- " + jstr(m, "name") + ": " + word
		if st == "off" || st == "down" || st == "pending" {
			lines = append(lines, line)
			continue
		}
		if cpu, ok := m["cpu"].(map[string]any); ok {
			if p, ok := jnum(cpu, "pct"); ok {
				line += fmt.Sprintf(", CPU %d %%", int(math.Round(p)))
			}
			if t, ok := jnum(cpu, "tempC"); ok {
				line += fmt.Sprintf(", %d °C", int(math.Round(t)))
			}
		}
		if mem, ok := m["mem"].(map[string]any); ok {
			if p, ok := jnum(mem, "pct"); ok {
				line += fmt.Sprintf(", memoria %d %%", int(math.Round(p)))
			}
		}
		for _, g := range jitems(m["gpus"]) {
			if p, ok := jnum(g, "utilPct"); ok {
				line += fmt.Sprintf(", GPU %s %d %%", jstr(g, "name"), int(math.Round(p)))
			}
		}
		lines = append(lines, line)
	}
	return "Así están tus máquinas:\n" + strings.Join(lines, "\n")
}

func incidentsAnswer(r *chatResult) string {
	if r == nil {
		return "No he podido consultar las incidencias."
	}
	var lines []string
	for _, it := range jitems(r.data) {
		if it["endedAt"] != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", jstr(it, "monitorName"), map[string]string{"down": "caído", "degraded": "degradado"}[jstr(it, "status")], jstr(it, "message")))
	}
	if len(lines) == 0 {
		return "No hay incidencias abiertas. Todo en orden."
	}
	return fmt.Sprintf("Hay %d incidencias abiertas:\n%s", len(lines), strings.Join(lines, "\n"))
}

func statusAnswer(sum, svcs *chatResult) string {
	if sum == nil {
		return "No he podido consultar el estado."
	}
	m, _ := sum.data.(map[string]any)
	n := func(k string) int { f, _ := jnum(m, k); return int(f) }
	plural := func(k, one, many string) string {
		if n(k) == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n(k), many)
	}
	out := fmt.Sprintf("De tus %d monitores, %s, %s y %s. Hay %s.", n("total"),
		plural("up", "va bien", "van bien"), plural("degraded", "va lento o limitado", "van lentos o limitados"),
		plural("down", "está caído", "están caídos"), plural("incidentsOpen", "incidencia abierta", "incidencias abiertas"))
	if svcs != nil {
		var bad []string
		for _, s := range jitems(svcs.data) {
			switch jstr(s, "status") {
			case "down":
				bad = append(bad, "- "+jstr(s, "name")+": caído")
			case "degraded":
				bad = append(bad, "- "+jstr(s, "name")+": degradado")
			}
		}
		if len(bad) > 0 {
			out += "\nLo que necesita atención en Inicio:\n" + strings.Join(bad, "\n")
		}
	}
	return out
}

// AIServer is the demo AI server: free, with the speed of the real one.
func AIServer() *chat.ServerStats {
	return &chat.ServerStats{Model: "qwen2.5:14b", Slots: 2, TokensPerSec: 41.3, PrefillMs: 380, CachedPct: 82, VRAMUsed: 19_600_000_000, VRAMTotal: 24_000_000_000, Device: "NVIDIA GeForce RTX 3090"}
}
