package agent

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// Hand-made timers of two machines, written the way people write them.
func TestInspectUnits(t *testing.T) {
	cases := []struct {
		root, unit              string
		schedule, timeout, kind string
		persistent              bool
		requires                []string
		head                    string // what follows the shebang
		has                     []string
	}{
		{"media", "beets-import.service", "after 2h", "infinity", "task", false, []string{"docker.service"},
			"#!/bin/bash\n# Antes: /usr/local/sbin/beets-import.sh (unidad beets-import.service)\n",
			[]string{"# After=docker.service (Farranest ordena la tarea solo tras lo que requiere)", "# Requires= se escribe como Wants=: si docker.service se reinicia, la tarea no se para", "# OnFailure=aviso-fallo@%n.service (lo sustituyen los avisos de Farranest)", "# el timer tenía OnBootSec=15min (Farranest usa sus valores)"}},
		{"media", "feeds-refresh.service", "every 15min", "infinity", "task", false, nil,
			"#!/bin/bash\n# Antes: /usr/local/bin/feeds-refresh.sh (unidad feeds-refresh.service)\n",
			[]string{"# After=docker.service"}},
		{"media", "wiki-export.service", "*-*-* 04:10:00", "2h", "task", false, []string{"docker.service"},
			"#!/bin/bash\n# Antes: /usr/local/bin/wiki-export.sh 07:30 (unidad wiki-export.service)\n",
			[]string{"\nset -- markdown\n"}},
		{"media", "db-vacuum.service", "Mon,Thu *-*-* 03:00:00", "45min", "task", true, []string{"docker.service"},
			"#!/bin/bash\n# Antes: /usr/local/bin/db-vacuum.sh 40 (unidad db-vacuum.service)\n",
			[]string{"\nset -- 7\n"}},
		{"edge", "backup-sync.service", "every 6h", "infinity", "task", false, nil,
			"#!/bin/bash\n# Antes: /usr/local/bin/backup-sync.sh (unidad backup-sync.service)\n",
			[]string{"# After=network-online.target unbound.service", "# el timer tenía AccuracySec=1min"}},
	}
	for _, c := range cases {
		t.Run(c.unit, func(t *testing.T) {
			root := filepath.Join("testdata", "tasks", c.root)
			d, err := Inspect(&Config{}, root, c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if d.Schedule != c.schedule || d.Timeout != c.timeout || d.Kind != c.kind || d.Persistent != c.persistent || !reflect.DeepEqual(d.Requires, c.requires) ||
				d.Replaces != c.unit || !d.Enabled || d.Name != strings.TrimSuffix(c.unit, ".service") {
				t.Errorf("%+v", d)
			}
			if !strings.HasPrefix(d.Script, c.head) {
				t.Errorf("header:\n%s", d.Script[:min(len(d.Script), 400)])
			}
			for _, h := range c.has {
				if !strings.Contains(d.Script, h) {
					t.Errorf("falta %q", h)
				}
			}
			// The original body is all there, once.
			orig, _ := os.ReadFile(filepath.Join(root, strings.Fields(strings.TrimPrefix(strings.SplitN(c.head, "\n", 3)[1], "# Antes: "))[0]))
			if body := strings.SplitN(string(orig), "\n", 2)[1]; !strings.Contains(d.Script, body) {
				t.Error("el cuerpo del script original no está entero")
			}
			// backup-sync reads its token from a file: that is no written credential.
			if strings.Contains(d.Script, "credential written in it") {
				t.Error("aviso de credencial falso")
			}
		})
	}
}

// The four units Farranest couldn't take over before: two need a mount, one
// runs at boot, one when a folder has something. The two timers are rebuilt
// from what they do (daily 22:45, 12 h after each end). Their scripts are not here: the task calls them.
func TestInspectMountsBootAndPath(t *testing.T) {
	cases := []struct {
		root, unit, schedule, timeout, kind string
		requires, mounts                    []string
		has                                 []string
	}{
		{"edge", "borg-offsite.service", "*-*-* 22:45:00", "5h", "backup", nil, []string{"/mnt/archive"},
			[]string{"# After=network-online.target srv-photos.mount (Farranest ordena la tarea solo tras lo que requiere)",
				"renice -n 15 -p $$ >/dev/null\nionice -c 3 -p $$\nexec /etc/borg/offsite.sh\n"}},
		{"media", "media-scrub.service", "after 12h", "infinity", "task", nil, []string{"/srv/media"},
			[]string{"# OnFailure=aviso-fallo@%n.service", "\nexec /usr/local/bin/media-scrub.sh\n"}},
		{"media", "mesh-rejoin.service", "boot", "infinity", "task", []string{"docker.service"}, nil,
			[]string{"# After=docker.service network-online.target (Farranest ordena la tarea solo tras lo que requiere)", "# RemainAfterExit=",
				"cd /opt/stacks/mesh || exit 1\nset -e\n/bin/sleep 20\n/usr/bin/docker compose up -d --force-recreate mesh-node\n"}},
		{"media", "inbox-sort.service", "path /srv/drop/incoming", "infinity", "task", nil, nil,
			[]string{"\nexec /usr/local/bin/inbox-sort.sh\n"}},
	}
	for _, c := range cases {
		t.Run(c.unit, func(t *testing.T) {
			d, err := Inspect(&Config{}, filepath.Join("testdata", "tasks", c.root), c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if d.Schedule != c.schedule || d.Timeout != c.timeout || d.Kind != c.kind || !reflect.DeepEqual(d.Requires, c.requires) ||
				!reflect.DeepEqual(d.RequiresMounts, c.mounts) || d.Replaces != c.unit || !d.Enabled {
				t.Errorf("%+v", d)
			}
			for _, h := range c.has {
				if !strings.Contains(d.Script, h) {
					t.Errorf("falta %q en:\n%s", h, d.Script)
				}
			}
			svc, _, _ := unitText(d)
			for _, m := range c.mounts {
				if !strings.Contains(svc, "RequiresMountsFor="+m+"\n") {
					t.Errorf("la unidad no pide el montaje:\n%s", svc)
				}
			}
		})
	}

	root := writeUnits(t, map[string]string{
		"etc/systemd/system/dos.path":      "[Path]\nDirectoryNotEmpty=/a\nPathChanged=/b\n",
		"etc/systemd/system/dos.service":   "[Service]\nType=oneshot\nExecStart=/bin/true\n",
		"etc/systemd/system/otra.path":     "[Path]\nDirectoryNotEmpty=/a\nUnit=x.service\n",
		"etc/systemd/system/otra.service":  "[Service]\nType=oneshot\nExecStart=/bin/true\n",
		"etc/systemd/system/graf.service":  "[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=graphical.target\n",
		"etc/systemd/system/demon.service": "[Service]\nExecStart=/usr/bin/demonio\n[Install]\nWantedBy=multi-user.target\n",
		"etc/systemd/system/loose.service": "[Service]\nType=oneshot\nExecStart=/usr/local/bin/rotate.sh\n",
	})
	for unit, why := range map[string]string{
		"two.service":   "PathChanged",
		"otra.service":  "lanza x.service",
		"graf.service":  "graphical.target",
		"demon.service": "Type=simple",
	} {
		if _, err := Inspect(&Config{}, root, unit); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: quiero %q, sale %v", unit, why, err)
		}
	}
	// A oneshot nothing starts becomes a task run by hand.
	if d, err := Inspect(&Config{}, root, "loose.service"); err != nil || d.Schedule != "manual" {
		t.Errorf("loose: %+v %v", d, err)
	}
}

func writeUnits(t *testing.T, files map[string]string) string {
	root := t.TempDir()
	for p, s := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(s), 0o644)
	}
	return root
}

func TestInspectWrapsWhatTheTaskCantHold(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/copia.service": "[Unit]\nDescription=Copia de seguridad 100%% a USB\n[Service]\nType=oneshot\nUser=alex\nEnvironment=\"MODO=rápido y bien\" NIVEL=2\nEnvironmentFile=-/etc/copia.env\nWorkingDirectory=/srv/copias\nNice=10\nExecStart=/usr/bin/rsync -a \"/srv/con espacios\" /mnt/usb\n",
		"etc/systemd/system/copia.timer":   "[Timer]\nOnCalendar=daily\nOnCalendar=Sat 12:00\nPersistent=yes\n",
	})
	d, err := Inspect(&Config{}, root, "copia.service")
	if err != nil {
		t.Fatal(err)
	}
	want := `#!/bin/bash
# Antes: unidad copia.service
# el timer tenía también: Sat 12:00 (la tarea usa solo «daily»)
export MODO='rápido y bien'
export NIVEL=2
if [ -r /etc/copia.env ]; then set -a; . /etc/copia.env; set +a; fi
cd /srv/copias || exit 1
renice -n 10 -p $$ >/dev/null
runuser -u alex -- /bin/bash -s <<'FARRANEST_TAREA_FIN'
exec /usr/bin/rsync -a '/srv/con espacios' /mnt/usb
FARRANEST_TAREA_FIN
`
	if d.Script != want {
		t.Errorf("script:\n%s", d.Script)
	}
	if d.Title != "Copia de seguridad 100% a USB" || d.Kind != "backup" || d.Schedule != "daily" || !d.Persistent || d.Timeout != "infinity" {
		t.Errorf("%+v", d)
	}
}

func TestInspectWarnsAboutWrittenCredentials(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/avisa.service": "[Service]\nExecStart=/usr/local/bin/avisa.sh\n",
		"etc/systemd/system/avisa.timer":   "[Timer]\nOnUnitActiveSec=10min\n",
		"usr/local/bin/avisa.sh":           "#!/bin/sh\ncurl -u farranest:Sup3rSecreta https://ntfy.home.arpa/x -d hola\n",
	})
	d, err := Inspect(&Config{}, root, "avisa.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.Script, "#!/bin/sh\n# AVISO: este script lleva una credencial escrita; muévela a un fichero\n# Antes: /usr/local/bin/avisa.sh") ||
		!strings.Contains(d.Script, "Sup3rSecreta") {
		t.Errorf("el aviso va arriba y la credencial no se toca:\n%s", d.Script)
	}
}

func TestInspectRefuses(t *testing.T) {
	root := writeUnits(t, map[string]string{
		"etc/systemd/system/quota.service":   "[Service]\nExecStart=/bin/true\nCPUQuota=20%\n",
		"etc/systemd/system/quota.timer":     "[Timer]\nOnCalendar=daily\n",
		"etc/systemd/system/bare.service":    "[Service]\nExecStart=/bin/true\n",
		"etc/systemd/system/esp.service":     "[Service]\nExecStart=/usr/bin/aviso %n\n",
		"etc/systemd/system/esp.timer":       "[Timer]\nOnCalendar=daily\n",
		"etc/systemd/system/cond.service":    "[Unit]\nConditionACPower=true\n[Service]\nExecStart=/bin/true\n",
		"etc/systemd/system/cond.timer":      "[Timer]\nOnCalendar=daily\n",
		"usr/lib/systemd/system/pkg.service": "[Service]\nExecStart=/bin/true\n",
	})
	for unit, why := range map[string]string{
		"cuota.service":          "CPUQuota",
		"sin.service":            "Type=simple sin timer",
		"esp.service":            "especificadores",
		"cond.service":           "ConditionACPower",
		"pkg.service":            "escritas a mano",
		"upgrade@201.service": "plantilla",
		"farranest-task-x.service":    "ya es de Farranest",
	} {
		if _, err := Inspect(&Config{}, root, unit); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: quiero %q, sale %v", unit, why, err)
		}
	}
}

func TestSpanOf(t *testing.T) {
	for in, want := range map[string]string{"60s": "1min", "30min": "30min", "1h 30min": "90min", "12h": "12h", "90": "90s", "2d": "2d", "1w": "7d"} {
		d, err := spanOf(in)
		if err != nil || spanText(d) != want {
			t.Errorf("%s: %s %v", in, spanText(d), err)
		}
	}
	if _, err := spanOf("pronto"); err == nil {
		t.Error("tiempo no válido")
	}
}

// Applying a task that replaces a hand-made unit stops and disables its
// timer once; turning the task off doesn't bring the old one back.
func TestApplyRetiresReplacedTimer(t *testing.T) {
	ts, sd := newTestTasks(t)
	sd.active["beets-import.timer"], sd.file["beets-import.timer"] = "active", "enabled"
	d := sampleTask()
	d.Replaces = "beets-import.service"
	apply(t, ts, d)
	if sd.active["beets-import.timer"] != "inactive" || sd.file["beets-import.timer"] != "" {
		t.Fatalf("el timer viejo sigue: %v %v", sd.active, sd.file)
	}
	sd.calls = nil
	apply(t, ts, d)
	if len(sd.calls) != 0 {
		t.Fatalf("idempotente: %v", sd.calls)
	}
	d.Enabled = false
	apply(t, ts, d)
	apply(t, ts)
	for _, c := range sd.calls {
		if strings.Contains(c, "beets-import.timer") && !strings.Contains(c, "farranest-task") {
			t.Errorf("desactivar o quitar la tarea no toca el timer viejo: %v", sd.calls)
		}
	}
	bad := sampleTask()
	bad.Replaces = "farranest-agent.service"
	if err := ValidateTask(bad); err == nil {
		t.Error("replaces no admite unidades de Farranest")
	}
	// A task that failed to apply leaves the old timer running.
	ts2, sd2 := newTestTasks(t)
	sd2.active["beets-import.timer"] = "active"
	sd2.fail["farranest-task-beets-import.service"] = context.DeadlineExceeded
	if r := apply(t, ts2, d2(d)); r.Errors == nil || sd2.active["beets-import.timer"] != "active" {
		t.Errorf("con la tarea rota el viejo sigue: %v %v", r.Errors, sd2.active)
	}
}

func d2(d agentproto.TaskDef) agentproto.TaskDef { d.Enabled = true; return d }
