package agent

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// tasks.inspect: read a timer someone wrote by hand in /etc/systemd/system
// and propose the Farranest task that would replace it. Nothing is changed. What
// the task can't hold in its fields goes into the script (cd, export, runuser,
// renice…) or into a comment there; what can't be kept at all is an error, so
// nothing is dropped silently.

const handUnitDir = "/etc/systemd/system"

// unitFile is a parsed unit: section → key → values in order (a key may
// repeat; an empty assignment resets the list, as systemd does).
type unitFile map[string]map[string][]string

func parseUnit(data string, into unitFile) {
	section := ""
	sc := bufio.NewScanner(strings.NewReader(data))
	var cont string
	for sc.Scan() {
		line := cont + sc.Text()
		cont = ""
		if strings.HasSuffix(line, "\\") {
			cont = strings.TrimSuffix(line, "\\") + " "
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			if into[section] == nil {
				into[section] = map[string][]string{}
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || section == "" {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if v == "" {
			delete(into[section], k)
			continue
		}
		into[section][k] = append(into[section][k], v)
	}
}

// readUnit reads a hand-made unit and its drop-ins.
func readUnit(root, name string) (unitFile, error) {
	p := filepath.Join(root, handUnitDir, name)
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, fmt.Errorf("%s no está en %s: solo se adoptan unidades escritas a mano", name, handUnitDir)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s es un enlace en %s, no una unidad escrita a mano", name, handUnitDir)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	u := unitFile{}
	parseUnit(string(b), u)
	drop, _ := filepath.Glob(filepath.Join(root, handUnitDir, name+".d", "*.conf"))
	sort.Strings(drop)
	for _, d := range drop {
		if b, err := os.ReadFile(d); err == nil {
			parseUnit(string(b), u)
		}
	}
	return u, nil
}

func (u unitFile) get(section, key string) []string { return u[section][key] }

func (u unitFile) last(section, key string) string {
	v := u[section][key]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// words splits a list value («a.service b.service») into its items.
func (u unitFile) words(section, key string) []string {
	var out []string
	for _, v := range u[section][key] {
		out = append(out, strings.Fields(v)...)
	}
	return out
}

// What a service may carry. handled: turned into fields or script lines;
// noted: only kept as a comment (it changes nothing a Farranest task needs).
var (
	unitKeysNoted = map[string]string{
		"After":         "Farranest ordena la tarea solo tras lo que requiere",
		"Wants":         "Farranest arranca solo lo que la tarea requiere",
		"OnFailure":     "lo sustituyen los avisos de Farranest",
		"Documentation": "",
	}
	serviceKeys = map[string]bool{"Type": true, "ExecStart": true, "ExecStartPre": true, "ExecStartPost": true, "User": true, "Group": true,
		"Environment": true, "EnvironmentFile": true, "WorkingDirectory": true, "Nice": true, "IOSchedulingClass": true,
		"IOSchedulingPriority": true, "TimeoutStartSec": true, "TimeoutSec": true, "RemainAfterExit": true}
	timerKeysNoted = map[string]bool{"OnBootSec": true, "OnStartupSec": true, "AccuracySec": true, "RandomizedDelaySec": true, "Unit": false}
	credential     = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(token|password|passwd|secret|api[_-]?key)\s*[=:]\s*["']?[A-Za-z0-9+/_.~-]{8,}`),
		regexp.MustCompile(`(?i)authorization:\s*(bearer|basic|token)\s+[A-Za-z0-9+/_.~=-]{8,}`),
		regexp.MustCompile(`\s-u\s+["']?[^\s"'$:]+:[^\s"'$]{4,}`),
	}
	safeWord = regexp.MustCompile(`^[A-Za-z0-9@%+=:,./_-]+$`)
)

// shellQuote quotes a word for bash.
func shellQuote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// splitExec splits an Exec line into its prefix flags and argv, following
// systemd's quoting. Specifiers and variables would expand differently in a
// script: those are refused.
func splitExec(line string) (prefix string, argv []string, err error) {
	for line != "" && strings.ContainsRune("-@+!:", rune(line[0])) {
		prefix += line[:1]
		line = line[1:]
	}
	if strings.Contains(strings.ReplaceAll(line, "%%", ""), "%") {
		return "", nil, fmt.Errorf("la orden usa especificadores de systemd (%%…): hay que adaptarla a mano")
	}
	if strings.Contains(line, "$") {
		return "", nil, fmt.Errorf("la orden usa variables ($…) que systemd expande a su manera: hay que adaptarla a mano")
	}
	var cur strings.Builder
	in, quoted := rune(0), false
	for _, r := range line {
		switch {
		case in != 0 && r == in:
			in = 0
		case in != 0:
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			in, quoted = r, true
		case r == ' ' || r == '\t':
			if cur.Len() > 0 || quoted {
				argv = append(argv, cur.String())
				cur.Reset()
				quoted = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if in != 0 {
		return "", nil, errors.New("comillas sin cerrar en la orden")
	}
	if cur.Len() > 0 || quoted {
		argv = append(argv, cur.String())
	}
	if len(argv) == 0 {
		return "", nil, errors.New("orden vacía")
	}
	return prefix, argv, nil
}

// spanOf reads a systemd time span («30min», «1h 30min», «60», «12h») as a
// duration. A bare number is seconds.
func spanOf(s string) (time.Duration, error) {
	units := map[string]time.Duration{"us": time.Microsecond, "usec": time.Microsecond, "ms": time.Millisecond, "msec": time.Millisecond,
		"": time.Second, "s": time.Second, "sec": time.Second, "second": time.Second, "seconds": time.Second,
		"m": time.Minute, "min": time.Minute, "minute": time.Minute, "minutes": time.Minute,
		"h": time.Hour, "hr": time.Hour, "hour": time.Hour, "hours": time.Hour,
		"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour, "w": 7 * 24 * time.Hour, "week": 7 * 24 * time.Hour, "weeks": 7 * 24 * time.Hour}
	re := regexp.MustCompile(`(\d+)\s*([a-z]*)`)
	rest := strings.TrimSpace(s)
	var total time.Duration
	for rest != "" {
		m := re.FindStringSubmatchIndex(rest)
		if m == nil || m[0] != 0 {
			return 0, fmt.Errorf("tiempo no válido: %q", s)
		}
		n, _ := strconv.Atoi(rest[m[2]:m[3]])
		u, ok := units[rest[m[4]:m[5]]]
		if !ok {
			return 0, fmt.Errorf("tiempo no válido: %q", s)
		}
		total += time.Duration(n) * u
		rest = strings.TrimSpace(rest[m[1]:])
	}
	if total <= 0 {
		return 0, fmt.Errorf("tiempo no válido: %q", s)
	}
	return total, nil
}

// suggestName fits a unit name to the task name pattern.
func suggestName(unit string) string {
	n := strings.ToLower(strings.TrimSuffix(unit, ".service"))
	n = regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(n, "-")
	n = strings.Trim(n, "-")
	if len(n) > 40 {
		n = strings.TrimRight(n[:40], "-")
	}
	if n == "" {
		n = "tarea"
	}
	return n
}

// Inspect proposes the task that would replace a hand-made service run by
// a timer or a .path of the same name, or enabled to run at boot; a oneshot
// with none of them becomes a task run by hand. root is "" in production
// (tests set it).
func Inspect(cfg *Config, root, unit string) (agentproto.TaskDef, error) {
	var d agentproto.TaskDef
	if !ValidUnit(unit) || strings.Contains(unit, "@") {
		return d, fmt.Errorf("%q: solo unidades .service sin plantilla (las @ hay que adaptarlas a mano)", unit)
	}
	if strings.HasPrefix(unit, "farranest-") {
		return d, fmt.Errorf("%s ya es de Farranest", unit)
	}
	base := strings.TrimSuffix(unit, ".service")
	svc, err := readUnit(root, unit)
	if err != nil {
		return d, err
	}
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(root, handUnitDir, name))
		return err == nil
	}
	var tmr, pth unitFile
	switch {
	case exists(base + ".timer"):
		if tmr, err = readUnit(root, base+".timer"); err != nil {
			return d, err
		}
		if u := tmr.last("Timer", "Unit"); u != "" && u != unit {
			return d, fmt.Errorf("%s.timer lanza %s, no %s", base, u, unit)
		}
	case exists(base + ".path"):
		if pth, err = readUnit(root, base+".path"); err != nil {
			return d, err
		}
		if u := pth.last("Path", "Unit"); u != "" && u != unit {
			return d, fmt.Errorf("%s.path lanza %s, no %s", base, u, unit)
		}
	}
	var notes, problems []string

	// [Unit]
	desc := svc.last("Unit", "Description")
	if desc == "" {
		desc = base
	}
	desc = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ' '
		}
		return r
	}, desc)
	d.Title = strings.ReplaceAll(desc, "%%", "%")
	if len(d.Title) > 200 {
		d.Title = d.Title[:200]
	}
	d.Requires = svc.words("Unit", "Requires")
	for _, r := range d.Requires {
		if !taskRequire.MatchString(r) {
			problems = append(problems, fmt.Sprintf("Requires=%s no es una unidad que Farranest sepa requerir", r))
		}
	}
	if len(d.Requires) > 0 {
		notes = append(notes, "Requires= se escribe como Wants=: si "+strings.Join(d.Requires, " ")+" se reinicia, la tarea no se para")
	}
	d.RequiresMounts = svc.words("Unit", "RequiresMountsFor")
	for _, p := range d.RequiresMounts {
		if !validPath(p) {
			problems = append(problems, fmt.Sprintf("RequiresMountsFor=%s no es una ruta que Farranest sepa escribir", p))
		}
	}
	ukeys := make([]string, 0, len(svc["Unit"]))
	for k := range svc["Unit"] {
		ukeys = append(ukeys, k)
	}
	sort.Strings(ukeys)
	for _, k := range ukeys {
		switch k {
		case "Description", "Requires", "RequiresMountsFor":
		default:
			why, ok := unitKeysNoted[k]
			if !ok {
				problems = append(problems, fmt.Sprintf("[Unit] %s= (Farranest no lo expresa)", k))
				continue
			}
			if why != "" {
				notes = append(notes, fmt.Sprintf("%s=%s (%s)", k, strings.Join(svc.get("Unit", k), " "), why))
			}
		}
	}

	// [Service]
	keys := make([]string, 0, len(svc["Service"]))
	for k := range svc["Service"] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !serviceKeys[k] {
			problems = append(problems, fmt.Sprintf("[Service] %s= (Farranest no lo expresa)", k))
		}
	}
	switch t := svc.last("Service", "Type"); t {
	case "", "oneshot", "simple", "exec":
	default:
		problems = append(problems, fmt.Sprintf("Type=%s: una tarea de Farranest es un oneshot", t))
	}
	if svc.last("Service", "RemainAfterExit") != "" {
		notes = append(notes, "RemainAfterExit= (una tarea de Farranest termina con su script, así se puede lanzar otra vez)")
	}
	timeout := svc.last("Service", "TimeoutStartSec")
	if timeout == "" {
		timeout = svc.last("Service", "TimeoutSec")
	}
	switch {
	case timeout == "" || timeout == "infinity" || timeout == "0":
		// A oneshot (and a simple service, once started) runs without a time
		// limit by default: keep it that way.
		d.Timeout = "infinity"
	default:
		if dur, err := spanOf(timeout); err != nil {
			problems = append(problems, "TimeoutStartSec: "+err.Error())
		} else {
			d.Timeout = spanText(dur)
		}
	}

	d.Kind = classifyJob(cfg, unit, d.Title)
	if d.Kind == "" {
		d.Kind = "task"
	}
	switch {
	case tmr != nil:
		problems = append(problems, timerSchedule(&d, tmr, base, &notes)...)
	case pth != nil:
		problems = append(problems, pathSchedule(&d, pth, base)...)
	default:
		// Without a timer or a .path, a oneshot runs at boot or by hand; a
		// service of another type is a daemon, not a task.
		if t := svc.last("Service", "Type"); t != "oneshot" {
			problems = append(problems, fmt.Sprintf("Type=%s sin timer ni .path: es un servicio que se queda en marcha, no una tarea", cmp.Or(t, "simple")))
		}
		wanted := svc.words("Install", "WantedBy")
		switch {
		case len(wanted) == 0:
			d.Schedule = schedManual
		case len(wanted) == 1 && (wanted[0] == "multi-user.target" || wanted[0] == "default.target"):
			d.Schedule = schedBoot
		default:
			problems = append(problems, fmt.Sprintf("WantedBy=%s (Farranest arranca sus tareas solo desde multi-user.target)", strings.Join(wanted, " ")))
		}
		for _, k := range sortedKeys(svc["Install"]) {
			if k != "WantedBy" {
				problems = append(problems, fmt.Sprintf("[Install] %s= (Farranest no lo expresa)", k))
			}
		}
	}

	// The script.
	var commands [][]string // argv of each Exec line, in order
	var ignore []bool
	for _, k := range []string{"ExecStartPre", "ExecStart", "ExecStartPost"} {
		for _, line := range svc.get("Service", k) {
			prefix, argv, err := splitExec(line)
			if err != nil {
				problems = append(problems, k+": "+err.Error())
				continue
			}
			if strings.Trim(prefix, "-") != "" {
				problems = append(problems, fmt.Sprintf("%s con el prefijo %q: hay que adaptarlo a mano", k, prefix))
				continue
			}
			commands = append(commands, argv)
			ignore = append(ignore, strings.Contains(prefix, "-"))
		}
	}
	if len(svc.get("Service", "ExecStart")) == 0 {
		problems = append(problems, "el servicio no tiene ExecStart")
	}
	if len(problems) > 0 {
		return d, errors.New("no se puede sustituir sin perder algo: " + strings.Join(problems, "; "))
	}

	var head, prelude []string // head: comments; prelude: lines before the body
	for _, e := range svc.get("Service", "Environment") {
		_, assigns, err := splitExec(e)
		if err != nil {
			return d, errors.New("Environment: " + err.Error())
		}
		for _, a := range assigns {
			k, v, ok := strings.Cut(a, "=")
			if !ok || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(k) {
				return d, fmt.Errorf("Environment: %q no es NOMBRE=valor", a)
			}
			prelude = append(prelude, "export "+k+"="+shellQuote(v))
		}
	}
	for _, f := range svc.get("Service", "EnvironmentFile") {
		optional := strings.HasPrefix(f, "-")
		f = strings.TrimPrefix(f, "-")
		if optional {
			prelude = append(prelude, fmt.Sprintf("if [ -r %s ]; then set -a; . %s; set +a; fi", shellQuote(f), shellQuote(f)))
		} else {
			prelude = append(prelude, fmt.Sprintf("set -a; . %s; set +a", shellQuote(f)))
		}
	}
	user := svc.last("Service", "User")
	if w := svc.last("Service", "WorkingDirectory"); w != "" {
		optional := strings.HasPrefix(w, "-")
		w = strings.TrimPrefix(w, "-")
		if w == "~" {
			if user == "" {
				w = "/root"
			} else {
				w = "~" + user
			}
		}
		cd := "cd " + shellQuote(w)
		if strings.HasPrefix(w, "~") {
			cd = "cd " + w // bash expands ~user
		}
		if optional {
			cd += " 2>/dev/null || true"
		} else {
			cd += " || exit 1"
		}
		prelude = append(prelude, cd)
	}
	if n := svc.last("Service", "Nice"); n != "" {
		if _, err := strconv.Atoi(n); err != nil {
			return d, fmt.Errorf("Nice=%s no es un número", n)
		}
		prelude = append(prelude, "renice -n "+n+" -p $$ >/dev/null")
	}
	if c := svc.last("Service", "IOSchedulingClass"); c != "" || svc.last("Service", "IOSchedulingPriority") != "" {
		class := map[string]string{"": "2", "realtime": "1", "best-effort": "2", "idle": "3", "1": "1", "2": "2", "3": "3"}[c]
		if class == "" {
			return d, fmt.Errorf("IOSchedulingClass=%s no se puede pasar a ionice", c)
		}
		line := "ionice -c " + class
		if p := svc.last("Service", "IOSchedulingPriority"); p != "" && class != "3" {
			line += " -n " + shellQuote(p)
		}
		prelude = append(prelude, line+" -p $$")
	}

	// One script command and nothing else: its content goes into the task.
	var body []string
	shebang := "#!/bin/bash"
	if len(commands) == 1 && !ignore[0] {
		argv := commands[0]
		if content, ok := readScript(root, argv[0]); ok {
			lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
			if strings.HasPrefix(lines[0], "#!") {
				shebang, lines = lines[0], lines[1:]
			}
			head = append(head, fmt.Sprintf("# Antes: %s (unidad %s)", strings.Join(quoteAll(argv), " "), unit))
			if len(argv) > 1 {
				body = append(body, "set -- "+strings.Join(quoteAll(argv[1:]), " "))
			}
			body = append(body, lines...)
		}
	}
	if body == nil {
		head = append(head, fmt.Sprintf("# Antes: unidad %s", unit))
		if len(commands) > 1 {
			// systemd stops at the first failing command; so does this.
			body = append(body, "set -e")
		}
		for i, argv := range commands {
			line := strings.Join(quoteAll(argv), " ")
			if ignore[i] {
				line += " || true"
			}
			if len(commands) == 1 && !ignore[i] {
				line = "exec " + line
			}
			body = append(body, line)
		}
	}
	for _, n := range notes {
		head = append(head, "# "+n)
	}
	if g := svc.last("Service", "Group"); g != "" && user == "" {
		return d, errors.New("Group= sin User=: hay que adaptarlo a mano")
	}
	if user != "" {
		// The body runs as the unit's user, like User= did; what came before
		// (cd, export, renice) stays with it through the environment.
		args := []string{"runuser", "-u", shellQuote(user)}
		if g := svc.last("Service", "Group"); g != "" {
			args = append(args, "-g", shellQuote(g))
		}
		marker := "FARRANEST_TAREA_FIN"
		for strings.Contains(strings.Join(body, "\n"), marker) {
			marker += "_"
		}
		inner := append([]string{}, body...)
		body = []string{strings.Join(args, " ") + " -- /bin/bash -s <<'" + marker + "'"}
		body = append(body, inner...)
		body = append(body, marker)
	}
	script := shebang + "\n" + strings.Join(head, "\n") + "\n"
	if len(prelude) > 0 {
		script += strings.Join(prelude, "\n") + "\n"
	}
	script += strings.Join(body, "\n") + "\n"
	for _, re := range credential {
		if re.MatchString(script) {
			script = shebang + "\n# AVISO: este script lleva una credencial escrita; muévela a un fichero\n" + strings.TrimPrefix(script, shebang+"\n")
			break
		}
	}
	d.Name, d.Script, d.Enabled, d.Replaces = suggestName(unit), script, true, unit
	if err := ValidateTask(d); err != nil {
		return d, fmt.Errorf("la propuesta no es válida: %w", err)
	}
	return d, nil
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// timerSchedule sets the task's schedule from a hand-made timer and returns
// what it can't keep.
func timerSchedule(d *agentproto.TaskDef, tmr unitFile, base string, notes *[]string) (problems []string) {
	scheds := append([]string{}, tmr.get("Timer", "OnCalendar")...)
	for _, kw := range [][2]string{{"OnUnitActiveSec", "every"}, {"OnUnitInactiveSec", "after"}} {
		k, word := kw[0], kw[1]
		for _, v := range tmr.get("Timer", k) {
			dur, err := spanOf(v)
			if err != nil {
				problems = append(problems, k+": "+err.Error())
				continue
			}
			scheds = append(scheds, word+" "+spanText(dur))
		}
	}
	if tmr.get("Timer", "OnActiveSec") != nil {
		problems = append(problems, "OnActiveSec= (Farranest no lo expresa)")
	}
	switch len(scheds) {
	case 0:
		problems = append(problems, base+".timer no tiene OnCalendar, OnUnitActiveSec ni OnUnitInactiveSec")
	default:
		// Calendars first: the one a person reads as «the» schedule.
		d.Schedule = scheds[0]
		if len(scheds) > 1 {
			*notes = append(*notes, "el timer tenía también: "+strings.Join(scheds[1:], "; ")+" (la tarea usa solo «"+d.Schedule+"»)")
		}
	}
	// Persistent only acts on calendars (systemd ignores it for intervals).
	if p := tmr.last("Timer", "Persistent"); (p == "true" || p == "yes" || p == "1") && len(tmr.get("Timer", "OnCalendar")) > 0 {
		d.Persistent = true
	}
	for _, k := range sortedKeys(tmr["Timer"]) {
		switch {
		case k == "OnCalendar" || k == "OnUnitActiveSec" || k == "OnUnitInactiveSec" || k == "Persistent" || k == "Unit" || k == "OnActiveSec":
		case timerKeysNoted[k]:
			v := tmr.last("Timer", k)
			if k == "OnBootSec" && (v == "2min" || v == "120") {
				continue // what Farranest's interval tasks use
			}
			*notes = append(*notes, fmt.Sprintf("el timer tenía %s=%s (Farranest usa sus valores)", k, v))
		default:
			problems = append(problems, fmt.Sprintf("[Timer] %s= (Farranest no lo expresa)", k))
		}
	}
	return problems
}

// pathSchedule sets «path <dir>» from a hand-made .path that watches one
// folder with DirectoryNotEmpty=, the only condition Farranest writes.
func pathSchedule(d *agentproto.TaskDef, pth unitFile, base string) (problems []string) {
	dirs := pth.get("Path", "DirectoryNotEmpty")
	switch {
	case len(dirs) != 1:
		problems = append(problems, base+".path no vigila una sola carpeta con DirectoryNotEmpty=")
	case !validPath(dirs[0]) || dirs[0] == "/":
		problems = append(problems, fmt.Sprintf("DirectoryNotEmpty=%s no es una ruta que Farranest sepa escribir", dirs[0]))
	default:
		d.Schedule = "path " + dirs[0]
	}
	for _, k := range sortedKeys(pth["Path"]) {
		if k != "DirectoryNotEmpty" && k != "Unit" {
			problems = append(problems, fmt.Sprintf("[Path] %s= (Farranest no lo expresa)", k))
		}
	}
	for _, k := range sortedKeys(pth["Unit"]) {
		if k != "Description" && k != "Documentation" {
			problems = append(problems, fmt.Sprintf("%s.path: [Unit] %s= (Farranest no lo expresa)", base, k))
		}
	}
	return problems
}

func quoteAll(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = shellQuote(a)
	}
	return out
}

// readScript returns a shell script's content (bash or sh, by its shebang).
// A binary, python or anything else is called as it is.
func readScript(root, p string) (string, bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil || len(b) > 1<<20 {
		return "", false
	}
	first, _, _ := strings.Cut(string(b), "\n")
	if !regexp.MustCompile(`^#!\s*(/usr)?/bin/(env\s+)?(ba)?sh\b`).MatchString(first) {
		return "", false
	}
	return string(b), true
}
