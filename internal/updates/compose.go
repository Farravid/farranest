package updates

import (
	"context"
	"fmt"
	"path"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/upd"
)

// Third-party apps (ARCHITECTURE.md, «Apps de terceros: el compose del
// host»): their compose lives only on the host, so Farranest does what the person
// would do there, through the machine's agent: change the tag in the image:
// line, docker compose pull and up -d for that service, verify, and put the
// file and the previous image back if it fails. If it failed, the AI proposes
// a change of the compose or .env and Farranest applies it alone, once, with the
// same verification.

func (m *Manager) host() upd.HostCompose {
	if m.Host == nil {
		return nil
	}
	return m.Host()
}

func splitFiles(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// hostLocate finds the compose of a container on its machine. A location
// with Line 0 and an error: the file is there but Farranest can't change it.
func (m *Manager) hostLocate(ctx context.Context, t Target) (*upd.HostLocation, error) {
	h := m.host()
	if h == nil {
		return nil, nil
	}
	l := t.Labels
	loc, err := h.Locate(ctx, t.MachineID, l["com.docker.compose.project"], l["com.docker.compose.project.working_dir"],
		splitFiles(l["com.docker.compose.project.config_files"]), l["com.docker.compose.service"], t.Image)
	if err != nil {
		m.log().Debug("compose del host: no se puede cambiar", "container", t.ID, "err", err)
	}
	return loc, err
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

func (x *exec) editID() string { return fmt.Sprintf("run-%d", x.run.ID) }

// applyCompose is the «compose» and «deploy» steps of a compose run.
func (x *exec) applyCompose(ctx context.Context) bool {
	h := x.m.host()
	x.step("compose", "running", "")
	if h == nil {
		x.step("compose", "failed", "Farranest no puede cambiar composes en esta máquina")
		x.fail(ctx, "No se puede cambiar el compose: el agente de la máquina no lo permite")
		return false
	}
	loc, lerr := x.m.hostLocate(ctx, x.t)
	if loc == nil || loc.Line == 0 {
		x.step("compose", "failed", "No se encontró la línea image: en el compose del host")
		x.run.Transient = upd.Transient(lerr)
		x.fail(ctx, "No se encontró dónde cambiar la imagen en el compose: actualízalo a mano")
		return false
	}
	if x.run.RevertOf == nil && x.run.To.Digest != "" && x.m.Registry != nil {
		// docker compose pull takes what the tag points to now; the agent
		// can't pull a digest. A tag that moved since the check would bring
		// an image nobody assessed and that isn't old enough yet.
		if mf, err := x.m.Registry.Resolve(ctx, x.to); err == nil && mf.Digest != "" && mf.Digest != x.run.To.Digest {
			x.step("compose", "skipped", "El tag "+x.to.Tag+" apunta ya a otra imagen")
			x.supersede(ctx, fmt.Sprintf("El tag %s apunta ya a otra imagen (%s) que la evaluada (%s): no se ha cambiado nada; la próxima comprobación evalúa la nueva", x.to.Tag, shortDigest(mf.Digest), shortDigest(x.run.To.Digest)))
			return false
		}
	}
	x.run.HostLoc = loc
	x.m.saveRun(ctx, x.run)
	if !x.backup(ctx, h, *loc) {
		return false
	}

	var files []upd.RepoFile
	msg := ""
	if x.run.FixID != 0 {
		d, err := x.m.loadFix(ctx, `WHERE id=?`, x.run.FixID)
		if err != nil {
			x.step("compose", "failed", "No se encuentra la propuesta")
			x.fail(ctx, "No se encuentra la propuesta de arreglo")
			return false
		}
		fs, err := x.m.rebuildHostFix(ctx, h, d)
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.fail(ctx, "No se pudo preparar el arreglo: "+err.Error())
			return false
		}
		var names []string
		for _, f := range fs {
			files = append(files, upd.RepoFile{Path: f.Path, Content: []byte(f.NewReal), SHA: f.SHA})
			names = append(names, f.Path)
		}
		msg = "Arreglo de la IA escrito en " + strings.Join(names, ", ")
	} else if x.run.To.Tag != x.ref.Tag {
		f, err := h.ReadFile(ctx, loc.MachineID, loc.Path)
		if err != nil || f == nil {
			x.step("compose", "failed", fmt.Sprintf("No se pudo leer %s: %v", loc.Path, err))
			x.run.Transient = upd.Transient(err)
			x.forgetSnapshot(ctx)
			x.fail(ctx, "No se pudo leer el compose del host")
			return false
		}
		out, line, err := gitops.EditImageLine(f.Content, loc.Service, x.ref, x.to)
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.fail(ctx, "No se puede cambiar la línea image: "+err.Error())
			return false
		}
		files = []upd.RepoFile{{Path: loc.Path, Content: out, SHA: f.SHA}}
		msg = fmt.Sprintf("%s:%d dice ahora %s", loc.Path, line, x.run.To.Tag)
	}
	if len(files) > 0 {
		e, err := h.WriteFiles(ctx, loc.MachineID, x.editID(), files)
		if err != nil {
			x.step("compose", "failed", err.Error())
			x.run.Transient = upd.Transient(err)
			x.forgetSnapshot(ctx)
			x.fail(ctx, "No se pudo escribir el compose (no se ha cambiado nada): "+err.Error())
			return false
		}
		x.run.HostEdit = &e
		x.step("compose", "ok", msg)
	} else {
		x.step("compose", "skipped", "")
	}

	// The state stays «applying» until verify: a restart in between goes back.
	x.step("deploy", "running", "")
	var from, to string
	if x.run.RevertOf != nil && x.run.To.Tag == x.ref.Tag && x.run.To.Digest != "" {
		// Back to an older digest of the same tag: docker compose can only
		// pull the tag, so the image still on the machine gets it back.
		from, to = x.ref.Name()+"@"+x.run.To.Digest, x.ref.Name()+":"+x.run.To.Tag
	}
	if err := h.Up(ctx, *loc, from, to); err != nil {
		// Pull or create failed: the new version never ran, going back is
		// safe, and the data needs no copy put back.
		x.step("deploy", "failed", err.Error())
		x.run.Transient = upd.Transient(err)
		x.forgetSnapshot(ctx)
		x.revertCompose(ctx, "docker compose no pudo levantar la versión nueva: "+err.Error())
		return false
	}
	if !x.waitDeploy(ctx, x.to, "deploy") {
		x.rollback(ctx, "La versión nueva no llegó a arrancar")
		return false
	}
	return true
}

// keepNew is the compose way to fail after a version change: the new version
// ran and may have migrated its data, and the old image on migrated data can
// break it for good. It stays; the person is told where the previous state
// is, and the AI tries a fix forward.
func (x *exec) keepNew(ctx context.Context, reason string) {
	if x.problem(ctx) == "" {
		x.noAutoFix = true
	}
	x.run.KeptNew = true
	x.addStep("revert", "skipped", "No se vuelve a "+x.run.From.Tag+": la versión nueva puede haber migrado sus datos")
	x.fail(ctx, reason+". Sigue en "+x.run.To.Tag+": volver a "+x.run.From.Tag+" sobre datos ya migrados puede romperla. "+
		"La versión anterior está en el snapshot de esta noche de la máquina y en la copia del compose que guarda el agente ("+x.editID()+").")
}

// revertCompose puts the compose (and any .env the fix changed) back and
// brings the previous version up again.
func (x *exec) revertCompose(ctx context.Context, reason string) {
	h := x.m.host()
	if h == nil || x.run.HostLoc == nil {
		x.revertFailed(ctx, reason, "Farranest ya no puede cambiar el compose de esta máquina")
		return
	}
	x.addStep("revert", "running", "Volver el compose y la imagen a "+x.run.From.Tag)
	if e := x.run.HostEdit; e != nil {
		if err := h.Restore(ctx, *e); err != nil {
			x.revertFailed(ctx, reason, "no se pudo restaurar el compose: "+err.Error())
			return
		}
	}
	data := ""
	if s := x.run.Snapshot; s != nil && x.run.From.Tag != x.run.To.Tag {
		// The new version ran and may have migrated the data: the old one
		// goes back onto the copy taken before.
		if err := h.RestoreSnapshot(ctx, *x.run.HostLoc, *s); err != nil {
			x.revertFailed(ctx, reason, "el compose ya está como antes, pero no se pudieron devolver sus datos a la copia ("+err.Error()+"); la app queda parada y la copia sigue en la máquina ("+s.ID+")")
			return
		}
		data = " y sus datos como estaban antes de actualizar"
	}
	var from, to string
	if x.run.From.Tag == x.ref.Tag && x.run.From.Digest != "" {
		// Same tag both ways: the previous image is still on the machine.
		from, to = x.ref.Name()+"@"+x.run.From.Digest, x.ref.Name()+":"+x.run.From.Tag
	}
	if err := h.Up(ctx, *x.run.HostLoc, from, to); err != nil {
		x.revertFailed(ctx, reason, "el compose ya está como antes, pero docker compose no pudo levantar la versión anterior: "+err.Error())
		return
	}
	back := x.ref
	back.Tag, back.Digest = x.run.From.Tag, ""
	if !x.waitDeploy(ctx, back, "revert") {
		x.revertFailed(ctx, reason, "el compose ya está como antes, pero la versión anterior no ha vuelto a arrancar")
		return
	}
	x.forgetHostEdit(ctx)
	x.forgetSnapshot(ctx)
	x.reverted(ctx, reason+". Se ha vuelto a "+x.run.From.Tag+" con el compose como estaba"+data+".")
}

func (x *exec) forgetHostEdit(ctx context.Context) {
	if x.run.HostEdit == nil {
		return
	}
	if h := x.m.host(); h != nil {
		if err := h.Forget(ctx, *x.run.HostEdit); err != nil {
			x.m.log().Warn("no se borró la copia del compose", "run", x.run.ID, "err", err)
		}
	}
}

// readHostFixFiles reads the compose and its env files from the host.
func (m *Manager) readHostFixFiles(ctx context.Context, h upd.HostCompose, loc upd.HostLocation) ([]*fixFile, error) {
	comp, err := h.ReadFile(ctx, loc.MachineID, loc.Path)
	if err != nil || comp == nil {
		return nil, fmt.Errorf("no se pudo leer %s: %v", loc.Path, err)
	}
	files := []*fixFile{{Path: loc.Path, Kind: "compose", SHA: comp.SHA, Real: string(comp.Content)}}
	for _, p := range envFiles(loc.Path, comp.Content, loc.Service) {
		if f, err := h.ReadFile(ctx, loc.MachineID, p); err == nil && f != nil {
			files = append(files, &fixFile{Path: p, Kind: "env", SHA: f.SHA, Real: string(f.Content)})
		}
	}
	for _, f := range files {
		if len(f.Real) > maxFixFile {
			return nil, fmt.Errorf("%s es demasiado grande para proponer un arreglo", f.Path)
		}
		f.Masked = maskFor(f.Kind, f.Real)
	}
	return files, nil
}

func (m *Manager) rebuildHostFix(ctx context.Context, h upd.HostCompose, d *fixData) ([]*fixFile, error) {
	if d.Answer == nil || d.Host == nil {
		return nil, fmt.Errorf("la propuesta está incompleta")
	}
	files, err := m.readHostFixFiles(ctx, h, *d.Host)
	if err != nil {
		return nil, err
	}
	if len(files) != len(d.Sources) {
		return nil, fmt.Errorf("los ficheros del servicio han cambiado desde la propuesta")
	}
	for _, f := range files {
		if d.Sources[f.Path] != f.SHA {
			return nil, fmt.Errorf("%s ha cambiado desde la propuesta", f.Path)
		}
	}
	from, to, err := fixRefs(d.Image, d.ToTag)
	if err != nil {
		return nil, err
	}
	return applyAnswer(files, *d.Answer, d.Host.Path, d.Host.Service, from, to)
}

// onlyEnvChanges reports whether a compose changed only in the environment of
// its services (the tag change is checked apart by applyAnswer). The AI read
// untrusted text (logs, release notes): a fix Farranest applies without a person
// may set variables, never a mount, a capability, the network or an env_file.
func onlyEnvChanges(before, after, service string) bool {
	var a, b map[string]any
	if yaml.Unmarshal([]byte(before), &a) != nil || yaml.Unmarshal([]byte(after), &b) != nil {
		return false
	}
	strip := func(doc map[string]any) {
		svcs, _ := doc["services"].(map[string]any)
		for name, v := range svcs {
			if s, ok := v.(map[string]any); ok {
				delete(s, "environment")
				if name == service {
					delete(s, "image")
				}
			}
		}
	}
	strip(a)
	strip(b)
	return reflect.DeepEqual(a, b)
}

// autoFix: after a compose update failed and was reverted, the AI proposes a
// fix and Farranest applies it alone, once: a fix run that fails
// is reverted and left for a person. A fix that changes more than variables
// waits for a person.
func (m *Manager) autoFix(ctx context.Context, runID int64) {
	if m.Fixer == nil || m.ReadOnly {
		return
	}
	actor := Actor{Name: "Farranest (IA)", Kind: "system"}
	f, err := m.ProposeFix(ctx, runID, actor)
	if err != nil {
		m.log().Info("arreglo automático: sin propuesta", "run", runID, "err", err)
		return
	}
	if f.State != FixProposed {
		if f.Error != nil {
			m.log().Info("arreglo automático: la IA no propuso nada aplicable", "run", runID, "why", *f.Error)
		}
		return
	}
	if why := m.needsReview(ctx, f.ID); why != "" {
		if m.Notify != nil {
			m.Notify(notify.Notification{Kind: "update.fix", Title: "Arreglo para revisar: " + f.ContainerID,
				Message:  "La IA propone un arreglo que " + why + ". Farranest no lo aplica solo: revísalo y aplícalo desde la actualización.",
				Severity: notify.SeverityWarning, Priority: 3, Tags: []string{"package", "wrench"}})
		}
		return
	}
	if _, err := m.OpenFixPR(ctx, f.ID, actor, true); err != nil {
		m.log().Warn("arreglo automático: no se pudo aplicar", "run", runID, "fix", f.ID, "err", err)
	}
}

// needsReview says why a host fix can't be applied without a person ("" =
// it only sets variables).
func (m *Manager) needsReview(ctx context.Context, fixID int64) string {
	d, err := m.loadFix(ctx, `WHERE id=?`, fixID)
	h := m.host()
	if err != nil || h == nil || d.Host == nil {
		return "no se pudo comprobar"
	}
	files, err := m.rebuildHostFix(ctx, h, d)
	if err != nil {
		return "no se pudo comprobar (" + err.Error() + ")"
	}
	for _, f := range files {
		if f.Kind == "compose" && !onlyEnvChanges(f.Real, f.NewReal, d.Host.Service) {
			return "cambia " + f.Path + " más allá de las variables de entorno"
		}
		if f.Kind == "env" && substitutes(f.Path, *d.Host) {
			// UPLOAD_LOCATION=/ here changes a volume of the compose without
			// changing the compose.
			return "cambia " + f.Path + ", del que docker compose saca las ${VARIABLES} del compose (volúmenes, puertos, imagen…)"
		}
	}
	return ""
}

// substitutes: p is the .env docker compose reads to fill ${VAR} in the
// compose (the one in the project folder), not just an env_file.
func substitutes(p string, loc upd.HostLocation) bool {
	return p == path.Join(loc.WorkingDir, ".env") || p == path.Join(path.Dir(loc.Path), ".env")
}

// startAutoFix runs autoFix outside the queue: asking the AI takes minutes.
func (x *exec) startAutoFix() {
	failed := x.run.State == RReverted || x.run.State == RFailed && x.run.KeptNew
	if x.run.Mode != "compose" || !failed || x.noAutoFix || x.run.Transient || x.run.FixID != 0 || x.run.RevertOf != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(x.m.ctx(), 10*time.Minute)
		defer cancel()
		x.m.autoFix(ctx, x.run.ID)
	}()
}
