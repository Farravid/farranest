package agentproto

import (
	"encoding/json"

	"github.com/farravid/farranest/internal/netcheck"
)

// Message is the envelope inside an encrypted frame.
//
// Agent → hub: hello, metrics, containers, units, egress, smart, jobs, packages, bye, result, stream, status.
// Hub → agent: welcome, status, cmd, cancel.
type Message struct {
	Type  string          `json:"type"`
	ID    string          `json:"id,omitempty"`   // command id (cmd, result, stream, cancel)
	Name  string          `json:"name,omitempty"` // command name
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
	Done  bool            `json:"done,omitempty"` // last frame of a stream
}

func Msg(typ string, data any) Message {
	m := Message{Type: typ}
	if data != nil {
		m.Data, _ = json.Marshal(data)
	}
	return m
}

// Commands is the closed set the hub may ask for, and the agent rejects any
// name not listed here. Only command.run runs a text of the hub's choosing, and
// only with allow.commands in agent.yml.
var Commands = map[string]bool{
	"containers.start":   true,
	"containers.stop":    true,
	"containers.restart": true,
	"containers.logs":    true,
	"containers.stats":   true,
	"units.status":       true,
	"units.logs":         true,
	"units.restart":      true,
	"compose.read":       true,
	"compose.write":      true,
	"compose.restore":    true,
	"compose.forget":     true,
	"compose.up":         true,
	// compose.snapshot copies an app's data before an update (as root, through
	// a one-off systemd unit, only with tasks.enabled); restore puts it back,
	// forget drops it.
	"compose.snapshot":         true,
	"compose.snapshot.restore": true,
	"compose.snapshot.forget":  true,
	// jobs.run starts a job now: one of Farranest's own tasks, or a unit agent.yml
	// lists in jobs.runnable.
	"jobs.run": true,
	// tasks.apply makes Farranest's tasks on this machine exactly the given set
	// (only with tasks.enabled in agent.yml).
	"tasks.apply": true,
	// tasks.inspect reads a hand-made timer's unit (UnitArgs) and proposes
	// the TaskDef that would replace it. It only reads.
	"tasks.inspect": true,
	// restic.* read a restic repository (ResticArgs) as root, through a
	// one-off systemd unit with fixed arguments (only with tasks.enabled).
	// restore writes only under /var/restores; check may also unlock
	// stale locks ("Doctor"). init creates a repository, only where restic
	// says there is none.
	"restic.snapshots": true,
	"restic.stats":     true,
	"restic.ls":        true,
	"restic.check":     true,
	"restic.restore":   true,
	"restic.init":      true,
	// checks.run makes one monitor check (CheckArgs) from this machine (only
	// with checks.enabled in agent.yml) and returns the verdict
	// (netcheck.Result), never the response.
	"checks.run": true,
	// look.* read the machine to find out why something fails (look.go):
	// allowed unless allow.look is false in agent.yml.
	"look.logs":      true,
	"look.processes": true,
	"look.disk":      true,
	"look.usage":     true,
	"look.units":     true,
	"look.unit":      true,
	"look.ports":     true,
	"look.container": true,
	"look.files":     true,
	"look.file":      true,
	// edit.* change one text of one file an app declares, inside compose.roots
	// (edit.go): only with allow.edit in agent.yml. preview writes nothing;
	// apply keeps a copy and writes; up recreates or restarts the app's
	// container; restore puts the copy back; end lets the copy go in 30 days.
	"edit.preview": true,
	"edit.apply":   true,
	"edit.up":      true,
	"edit.restore": true,
	"edit.end":     true,
	// command.run runs one command a person approved (CommandArgs), once, as
	// root; command.stop stops the one with that ID. Only with allow.commands.
	"command.run":  true,
	"command.stop": true,
}

// Status is the hub's verdict after the handshake.
type Status struct {
	State   string `json:"state"` // accepted | pending | rejected
	Message string `json:"message,omitempty"`
	Machine int64  `json:"machineId,omitempty"`
	// Containers false tells the agent not to report containers: on the hub's
	// own host the hub reads Docker itself through the socket proxy.
	Containers bool `json:"containers"`
}

type Inventory struct {
	Hostname     string `json:"hostname"`
	Name         string `json:"name,omitempty"` // display name from agent.yml
	OS           string `json:"os"`             // runtime.GOOS of the agent
	OSVersion    string `json:"osVersion"`
	Arch         string `json:"arch"`
	Chassis      string `json:"chassis"` // server, desktop, laptop, mini-pc, vm, unknown
	Power        string `json:"power"`   // always | intermittent (agent's suggestion; agent.yml can force it)
	AgentVersion string `json:"agentVersion"`
	// Interval is the seconds between reports (interval in agent.yml): the
	// hub waits three of them before calling a silent machine down.
	Interval int  `json:"interval,omitempty"`
	Local    bool `json:"local"` // connected through the hub's local socket
	// Role is "agent" (default, empty) or "scanner" (farranest-scanner, phase 4).
	Role string `json:"role,omitempty"`
	// Phase 7: the machine's addresses and default gateway (homelab map).
	Addrs   []Addr `json:"addrs,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	// Features the hub can't tell from the version: the Feature constants below.
	Features []string `json:"features,omitempty"`
}

// FeatureTaskTriggers: the agent understands the "boot", "path <dir>" and
// "manual" schedules and requiresMounts. An older agent would apply a task
// without its requiresMounts, silently, so the hub refuses to send it one.
const FeatureTaskTriggers = "tasks.triggers"

// FeatureResticInit: the agent answers restic.init.
const FeatureResticInit = "restic.init"

// FeatureChecks: the agent answers checks.run. FeatureChecksOff: it could, but
// checks.enabled is off in its agent.yml, so the web can tell a machine whose
// owner has not allowed it from one with an older agent.
const (
	FeatureChecks    = "checks.run"
	FeatureChecksOff = "checks.off"
)

// FeatureComposeEnv: compose.up takes EnvFiles. An older agent would ignore
// them, silently, and create the app again with its variables empty.
const FeatureComposeEnv = "compose.env"

// CheckArgs is one check for checks.run. Its secrets travel in plain inside
// the encrypted session.
type CheckArgs struct {
	netcheck.Spec
	// Forbidden are Farranest's own Docker API endpoints (tcp://ip:port, or
	// as configured when the hub can't resolve one). The agent on the hub's host can reach them, and never connects a check there.
	Forbidden []string `json:"forbidden,omitempty"`
}

// Addr is one address of a network interface (loopback and Docker bridges excluded).
type Addr struct {
	Iface string `json:"iface"`
	CIDR  string `json:"cidr"` // 192.168.1.10/24, 100.64.12.10/32
	MAC   string `json:"mac,omitempty"`
	// Contested is set by the hub, whatever the agent says: another machine
	// already holds this address, so nothing is attributed to this one by it.
	Contested bool `json:"contested,omitempty"`
	// ContestedPart, also the hub's: "ip" or "mac" when only that is another
	// machine's. Empty in a contested address: both, or stored by a hub that
	// did not tell them apart.
	ContestedPart string `json:"contestedPart,omitempty"`
}

// ContestedIP: another machine holds the IP.
func (a Addr) ContestedIP() bool { return a.Contested && a.ContestedPart != "mac" }

// ContestedMAC: another machine holds the MAC address.
func (a Addr) ContestedMAC() bool { return a.Contested && a.ContestedPart != "ip" }

type CPU struct {
	Pct   *float64 `json:"pct"`
	Load1 *float64 `json:"load1"`
	Cores int      `json:"cores"`
	TempC *float64 `json:"tempC"`
}

type Mem struct {
	UsedBytes  uint64   `json:"usedBytes"`
	TotalBytes uint64   `json:"totalBytes"`
	Pct        *float64 `json:"pct"`
}

type Disk struct {
	Mount      string   `json:"mount"`
	UsedBytes  uint64   `json:"usedBytes"`
	TotalBytes uint64   `json:"totalBytes"`
	Pct        float64  `json:"pct"`
	ReadBps    *float64 `json:"readBps"`
	WriteBps   *float64 `json:"writeBps"`
}

type Net struct {
	RxBps *float64 `json:"rxBps"`
	TxBps *float64 `json:"txBps"`
}

type GPU struct {
	Index     int      `json:"index"`
	Vendor    string   `json:"vendor"` // amd | nvidia
	Name      string   `json:"name"`
	BusyPct   *float64 `json:"busyPct"`
	VRAMUsed  *uint64  `json:"vramUsed"`
	VRAMTotal *uint64  `json:"vramTotal"`
	GTTUsed   *uint64  `json:"gttUsed"`
	GTTTotal  *uint64  `json:"gttTotal"`
	PowerW    *float64 `json:"powerW"`
	TempC     *float64 `json:"tempC"`
	Stale     bool     `json:"stale"` // a read timed out or failed and is backing off
}

type Metrics struct {
	At            int64  `json:"at"` // unix ms
	UptimeSeconds *int64 `json:"uptimeSeconds"`
	CPU           CPU    `json:"cpu"`
	Mem           Mem    `json:"mem"`
	Swap          Mem    `json:"swap"`
	// MemPressurePct is how much of the time since the last report some task
	// waited for memory. Nil from an agent or a kernel that doesn't measure it.
	MemPressurePct *float64 `json:"memPressurePct,omitempty"`
	Disks          []Disk   `json:"disks"`
	Net            Net      `json:"net"`
	GPUs           []GPU    `json:"gpus"`
}

type Container struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Image          string   `json:"image"`
	State          string   `json:"state"`
	Health         *string  `json:"health"`
	RestartCount   int      `json:"restartCount"`
	OOMKilled      bool     `json:"oomKilled"`
	ExitCode       int      `json:"exitCode"`
	StartedAt      *string  `json:"startedAt"`
	Ports          []string `json:"ports"`
	ComposeProject *string  `json:"composeProject"`
	ComposeService *string  `json:"composeService"`
	CPUPct         *float64 `json:"cpuPct"`
	MemBytes       *uint64  `json:"memBytes"`
	MemLimitBytes  *uint64  `json:"memLimitBytes"`
	NetRxBps       *float64 `json:"netRxBps"`
	NetTxBps       *float64 `json:"netTxBps"`
	// Phase 5: compose and farranest.update.* labels only, and the running image's
	// repo digests ("repo@sha256:…"), for the update checks.
	Labels       map[string]string `json:"labels,omitempty"`
	ImageDigests []string          `json:"imageDigests,omitempty"`
	// Phase 7 (homelab map). NetworkMode is "bridge", "host", "none", a
	// network name, or "container:<name>" (resolved from the id: a container
	// that uses another one's network, like a client behind gluetun).
	Networks     []ContainerNet `json:"networks,omitempty"`
	NetworkMode  string         `json:"networkMode,omitempty"`
	ExposedPorts []string       `json:"exposedPorts,omitempty"` // private ports, "2283/tcp"
	EnvHints     []EnvHint      `json:"envHints,omitempty"`
	// Created is when Docker made it; an agent that does not say it does not
	// say ExtraHosts either, the names its extra_hosts give it.
	Created    string   `json:"created,omitempty"`
	ExtraHosts []string `json:"extraHosts,omitempty"`
}

// ContainerNet is one Docker network a container is attached to.
type ContainerNet struct {
	Name    string   `json:"name"`
	Driver  string   `json:"driver,omitempty"` // bridge, macvlan, ipvlan, overlay
	IP      string   `json:"ip,omitempty"`
	Subnet  string   `json:"subnet,omitempty"` // CIDR
	Gateway string   `json:"gateway,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
}

// EnvHint is an environment variable that names another host or service
// (DB_HOSTNAME=immich-postgres, MQTT_SERVER=mqtt://mosquitto:1883). It is
// extracted on the machine itself: keys that look secret are never sent, and
// values keep only scheme://host:port (no user, password, path or query).
type EnvHint struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Egress is what the agent saw connected to public addresses since its last
// report (homelab map: what reaches internet, with or without a VPN). The
// agent samples open sockets every few seconds; a connection shorter than the
// sampling interval can be missed. Addresses in the LAN, Tailscale, Docker
// networks, loopback and link-local are never reported.
type Egress struct {
	From    int64        `json:"from"` // unix ms, first sample of this window
	To      int64        `json:"to"`   // unix ms, last sample
	Samples int          `json:"samples"`
	Flows   []EgressFlow `json:"flows"`
}

// EgressFlow is one owner talking to one public endpoint.
type EgressFlow struct {
	// Owner: a Docker container (full id from its cgroup), a systemd unit
	// ("tailscaled.service") or, for anything else, the process name.
	Container string `json:"container,omitempty"`
	Unit      string `json:"unit,omitempty"`
	Process   string `json:"process,omitempty"`
	Proto     string `json:"proto"`  // tcp | udp
	Remote    string `json:"remote"` // ip:port ([v6]:port)
	Seen      int    `json:"seen"`   // samples where it was open
	First     int64  `json:"first"`  // unix ms
	Last      int64  `json:"last"`
}

// SmartReport is the health of the machine's physical disks: smartctl for
// SATA, SAS and NVMe, sysfs for eMMC. Sent after each reading (at start and
// every smart.interval), and again on every new session. A disk asleep
// (standby) is left out rather than woken up: the hub keeps its last reading.
type SmartReport struct {
	At    int64       `json:"at"` // unix ms
	Disks []SmartDisk `json:"disks"`
	// Errors: what could not be read ("/dev/nvme0n1: permission denied").
	Errors []string `json:"errors,omitempty"`
}

// SmartDisk is one disk's last reading. Health is decided on the machine:
// failed when the disk says so (ATA overall status, an attribute failing
// now, an NVMe critical warning other than temperature, eMMC pre-EOL
// urgent). A temperature warning alone is a Warning, not a failure: some
// firmwares raise it on false readings.
type SmartDisk struct {
	// ID is stable across reboots and device renames: model and serial.
	ID            string `json:"id"`
	Device        string `json:"device"` // /dev/sda, /dev/nvme0n1, /dev/mmcblk0
	Type          string `json:"type"`   // sat | scsi | nvme | mmc
	Model         string `json:"model"`
	Serial        string `json:"serial"`
	Firmware      string `json:"firmware"`
	CapacityBytes uint64 `json:"capacityBytes"`
	RotationRPM   *int   `json:"rotationRpm"` // 0: SSD; nil: unknown
	Health        string `json:"health"`      // ok | failed
	// Warnings: temperature, prefail_past (an attribute crossed its
	// threshold in the past), error_log, selftest_failed, eol_warning.
	Warnings     []string `json:"warnings,omitempty"`
	TempC        *float64 `json:"tempC"`
	PowerOnHours *int64   `json:"powerOnHours"`
	PowerCycles  *int64   `json:"powerCycles"`
	// Counters the hub watches over time. Keys: reallocated, pending,
	// uncorrectable, reportedUncorrect, crc, mediaErrors, errorLog,
	// percentUsed, spare, spareThreshold, criticalWarning, unsafeShutdowns,
	// lifeTimeA, lifeTimeB, preEOL. Missing: the disk doesn't report it.
	Counters   map[string]int64 `json:"counters"`
	SelfTest   *SmartSelfTest   `json:"selfTest,omitempty"`
	Attributes []SmartAttr      `json:"attributes"`
}

// SmartAttr is one row of the disk's own table (ATA attributes, or the NVMe
// health log as name/value rows).
type SmartAttr struct {
	ID      int    `json:"id,omitempty"`
	Name    string `json:"name"`
	Value   *int   `json:"value,omitempty"`
	Worst   *int   `json:"worst,omitempty"`
	Thresh  *int   `json:"thresh,omitempty"`
	Raw     string `json:"raw"`
	Failing string `json:"failing,omitempty"` // now | past
	Prefail bool   `json:"prefail,omitempty"`
}

// SmartSelfTest is the most recent self-test in the disk's log.
type SmartSelfTest struct {
	Type   string `json:"type"`
	Result string `json:"result"`
	Passed bool   `json:"passed"`
	Hours  *int64 `json:"hours"` // power-on hours when it ran
}

// JobsReport (message "jobs") is what the machine's scheduled backups and
// automatic updates did, read without touching them: systemd timers and the
// journal of their services, the task logs of Proxmox VE (vzdump) and
// Proxmox Backup Server (GC, prune, verify), and the PBS datastores. Sent at
// the start of each session and whenever something in it changes.
type JobsReport struct {
	At     int64         `json:"at"` // unix ms
	Jobs   []Job         `json:"jobs"`
	Stores []BackupStore `json:"stores"`
	// Errors: what could not be read ("journalctl: …").
	Errors []string `json:"errors,omitempty"`
}

// Job is one scheduled task that makes a backup or installs updates.
type Job struct {
	// ID is stable on this machine: "systemd:<unit>", "vzdump:<vmid>",
	// "pbs:<task type>:<datastore>".
	ID     string `json:"id"`
	Kind   string `json:"kind"`   // backup | update | task
	Source string `json:"source"` // systemd | pve | pbs | farranest
	// Tool is a guess for display: restic, borg, kopia, rclone, rsync,
	// snapshot, vzdump, pbs, apt, script.
	Tool  string `json:"tool"`
	Title string `json:"title"` // the unit's Description, or what PVE/PBS calls it
	Unit  string `json:"unit,omitempty"`
	// Schedule as its owner writes it: "*-*-* 05:00:00", "03:00", "sat 05:40".
	Schedule string `json:"schedule,omitempty"`
	Next     int64  `json:"next,omitempty"` // unix ms; 0 when unknown
	// Runnable: listed in jobs.runnable of agent.yml, or one of Farranest's own
	// tasks, so the hub may start it.
	Runnable bool `json:"runnable,omitempty"`
	// Task names the Farranest task this job runs ("task:<name>" ids); empty for
	// jobs Farranest only reads. A systemd timer whose unit file someone wrote by
	// hand in /etc/systemd/system is reported with kind "task" even when it
	// is not a backup or an update, so nothing scheduled stays out of sight.
	Task string   `json:"task,omitempty"`
	Runs []JobRun `json:"runs"` // oldest first, the last 90 days
}

// TaskDef is one of Farranest's own tasks on a machine: a bash script run as root
// by systemd on a schedule. The agent writes /etc/farranest/tasks/<name>.sh and
// the units farranest-task-<name>.service and farranest-task-<name>.timer, links them
// into systemd and starts the timer. systemd does the scheduling and the
// running. The "farranest-task-" prefix keeps a task from colliding with Farranest's
// own units (farranest-agent, farranest-hostscan…) and is what polkit allows.
type TaskDef struct {
	// Name: [a-z0-9][a-z0-9-]{0,39}; the units are farranest-task-<name>.*.
	Name  string `json:"name"`
	Title string `json:"title"` // one line, the units' Description
	Kind  string `json:"kind"`  // backup | update | task
	// Schedule is one of:
	//   a systemd calendar ("*-*-* 05:00:00", "Sun 05:10") → OnCalendar;
	//   "every <duration>" ("every 5m") → OnUnitActiveSec, from each start;
	//   "after <duration>" ("after 30m") → OnUnitInactiveSec, from each end;
	//   "boot" → no timer: the service is enabled in multi-user.target and
	//     runs once per boot, never when it is applied;
	//   "path <dir>" ("path /srv/alertas") → farranest-task-<name>.path with
	//     DirectoryNotEmpty=<dir>: it runs whenever the folder has something;
	//   "manual" → only the service: it runs when started ("Run now",
	//     systemctl start farranest-task-<name>).
	// The two intervals start 2 min after boot.
	Schedule string `json:"schedule"`
	// Persistent runs a calendar task at boot if its time passed while the
	// machine was off.
	Persistent bool `json:"persistent,omitempty"`
	Enabled    bool `json:"enabled"`
	// Timeout is TimeoutStartSec ("4h", "infinity"); default 6h.
	Timeout string `json:"timeout,omitempty"`
	// Requires: units it needs running (After= and Wants=, so restarting one
	// does not restart the task), like docker.service.
	Requires []string `json:"requires,omitempty"`
	// RequiresMounts: absolute paths whose mounts must be up before it runs
	// (RequiresMountsFor=), like /mnt/storage.
	RequiresMounts []string `json:"requiresMounts,omitempty"`
	Script         string   `json:"script"` // bash, run as root
	// Replaces is a hand-made .service this task takes over: once the task
	// is applied and enabled, the agent stops and disables what started that
	// unit (its .timer, its .path, or the service itself when it ran at
	// boot; the files stay), so the two never run side by side.
	Replaces string `json:"replaces,omitempty"`
	// Plan: a backup defined by what it saves instead of by its script. The
	// hub writes Script from it (fleet.PlanScript); the agent only runs Script.
	Plan *BackupPlan `json:"plan,omitempty"`
}

// BackupPlan is a restic backup: what to save, to which of Farranest's
// repositories (one on the same machine), how much to keep and how to check it.
type BackupPlan struct {
	Repo    int64    `json:"repo"`
	Tag     string   `json:"tag"` // its snapshots, for forget and the checks
	Paths   []string `json:"paths"`
	Exclude []string `json:"exclude,omitempty"` // restic --exclude patterns
	// SQLite: live databases, copied with SQLite's backup API and checked
	// (integrity_check) before the backup; the copy is saved, the files not.
	SQLite []string `json:"sqlite,omitempty"`
	// Required: files that must be in every new snapshot, or the run fails.
	Required []string   `json:"required,omitempty"`
	Keep     BackupKeep `json:"keep"`
	// ReadDataOn: ISO weekday (1 Monday … 7 Sunday) when the check reads all
	// the data back; 0 = only the structure, every run.
	ReadDataOn int `json:"readDataOn,omitempty"`
	// ReadDataPct: the share (1-99 %) read back that day; 0 = all of it.
	// Reading hundreds of GB from a cloud remote every week is too slow.
	ReadDataPct int `json:"readDataPct,omitempty"`
	// PruneOn: ISO weekday when forget also prunes; 0 = every run. Pruning
	// rewrites packs, slow and fragile on cloud remotes.
	PruneOn int `json:"pruneOn,omitempty"`
	// WaitLock: a lock under /run/lock the backup waits for (up to 50 min),
	// e.g. the one a machine's update holds.
	WaitLock string `json:"waitLock,omitempty"`
	// Before: bash run as root before the copy, e.g. dumping the package list.
	Before string `json:"before,omitempty"`
	// CopyTo: other repositories that get this plan's snapshots after each
	// backup, with the same retention.
	CopyTo []PlanCopy `json:"copyTo,omitempty"`
}

// PlanCopy is another repository of a plan. The hub writes Script and runs
// it as a task of its own; what a client sends in it is ignored.
type PlanCopy struct {
	Repo   int64  `json:"repo"`
	Script string `json:"script,omitempty"`
}

// BackupKeep is restic forget's policy; all zero keeps everything.
type BackupKeep struct {
	Daily   int `json:"daily,omitempty"`
	Weekly  int `json:"weekly,omitempty"`
	Monthly int `json:"monthly,omitempty"`
	Yearly  int `json:"yearly,omitempty"`
}

// TasksApplyArgs is the whole set of Farranest tasks this machine must have.
// Tasks not in it are stopped and their files and units removed.
type TasksApplyArgs struct {
	Tasks []TaskDef `json:"tasks"`
}

// TasksApplyResult says what failed, by task name (empty: all applied).
type TasksApplyResult struct {
	Errors map[string]string `json:"errors,omitempty"`
}

// JobRun is one execution of a job.
type JobRun struct {
	ID     string `json:"id"`            // systemd invocation id, or the task's UPID
	Start  int64  `json:"start"`         // unix ms
	End    int64  `json:"end,omitempty"` // unix ms; 0 while running
	Result string `json:"result"`        // ok | warning | failed | running
	// Message says why it failed or warned: systemd's result ("exit-code"),
	// the task status ("job errors") and the last line the job logged.
	// It comes from the job's own output: untrusted.
	Message string       `json:"message,omitempty"`
	Restic  *ResticStats `json:"restic,omitempty"`
	// Copied is the date (unix ms) of the newest snapshot that a copy to
	// another repository saw there; 0 for other jobs and from older agents.
	Copied int64 `json:"copied,omitempty"`
}

// CopiedLine starts the line where a copy's script says that date.
const CopiedLine = "newest backup in this repository: "

// ResticStats sums up the summary lines restic printed in one run. A script
// may back up the same data to several repositories in one run: snapshots
// and added bytes add up (each repository receives them), files and
// processed bytes are the largest seen (the same data each time).
type ResticStats struct {
	Snapshots      int   `json:"snapshots"`
	Files          int64 `json:"files"`
	ProcessedBytes int64 `json:"processedBytes"`
	AddedBytes     int64 `json:"addedBytes"`
	// StoredBytes is AddedBytes after compression; 0 when restic didn't say.
	StoredBytes int64 `json:"storedBytes"`
}

// BackupStore is a Proxmox Backup Server datastore on this machine.
type BackupStore struct {
	Kind       string        `json:"kind"` // pbs
	Name       string        `json:"name"`
	Path       string        `json:"path"`
	TotalBytes uint64        `json:"totalBytes"`
	UsedBytes  uint64        `json:"usedBytes"`
	GC         *PBSGC        `json:"gc,omitempty"`
	Groups     []BackupGroup `json:"groups"`
}

// PBSGC is the datastore's last garbage collection (.gc-status).
type PBSGC struct {
	At           int64 `json:"at"` // unix ms, when it started
	IndexBytes   int64 `json:"indexBytes"`
	DiskBytes    int64 `json:"diskBytes"`
	RemovedBytes int64 `json:"removedBytes"`
	PendingBytes int64 `json:"pendingBytes"`
	StillBad     int64 `json:"stillBad"`
}

// BackupGroup is what a datastore keeps of one guest or host.
type BackupGroup struct {
	NS    string `json:"ns,omitempty"` // namespace; "" is the root
	Type  string `json:"type"`         // vm | ct | host
	ID    string `json:"id"`           // "201", "host-atlas"
	Count int    `json:"count"`
	First int64  `json:"first"` // unix ms of the oldest snapshot
	Last  int64  `json:"last"`  // unix ms of the newest
}

// PackagesReport (message "packages") is the state of the system packages:
// what an upgrade would install now (simulated, never applied), whether the
// running kernel is the newest one, and what was installed lately. Sent at
// the start of each session and whenever it changes.
type PackagesReport struct {
	At      int64  `json:"at"`      // unix ms
	Manager string `json:"manager"` // apt
	// ListsAt is when the package lists were last refreshed (apt update):
	// pending updates are as fresh as that.
	ListsAt int64        `json:"listsAt,omitempty"`
	Pending []PendingPkg `json:"pending"`
	Kernel  struct {
		Running string `json:"running"`
		Newest  string `json:"newest"`
	} `json:"kernel"`
	// RebootRequired: the running kernel is not the newest installed, or the
	// system asks for it (/run/reboot-required).
	RebootRequired bool     `json:"rebootRequired"`
	RebootPkgs     []string `json:"rebootPkgs,omitempty"`
	History        []AptRun `json:"history"` // oldest first, the last ~6 months
	Errors         []string `json:"errors,omitempty"`
}

// PendingPkg is one package an upgrade would install or change.
type PendingPkg struct {
	Name     string `json:"name"`
	From     string `json:"from,omitempty"` // "" when it would be newly installed
	To       string `json:"to"`
	Origin   string `json:"origin"` // "Debian:13.8/stable", "Debian-Security:13/stable-security"
	Security bool   `json:"security"`
}

// AptRun is one entry of /var/log/apt/history.log.
type AptRun struct {
	Start       int64  `json:"start"` // unix ms
	End         int64  `json:"end,omitempty"`
	Command     string `json:"command"` // "/usr/bin/unattended-upgrade", "apt-get -y dist-upgrade"
	RequestedBy string `json:"requestedBy,omitempty"`
	Upgraded    int    `json:"upgraded"`
	Installed   int    `json:"installed"`
	Removed     int    `json:"removed"`
	// Packages: "name old → new" (or "name new"), at most 300.
	Packages []string `json:"packages"`
	Error    string   `json:"error,omitempty"`
}

// JobArgs names a job for jobs.run.
type JobArgs struct {
	ID string `json:"id"`
}

type Unit struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	ActiveState string  `json:"activeState"`
	SubState    string  `json:"subState"`
	Since       *string `json:"since"`
	Restarts    int     `json:"restarts"`
	MainPID     *int    `json:"mainPid"`
	Ports       []int   `json:"ports"`
	Restartable bool    `json:"restartable"`
}

// Command arguments.
type ContainerArgs struct {
	Container string `json:"container"`
	Lines     int    `json:"lines,omitempty"`
	Follow    bool   `json:"follow,omitempty"`
	Since     int64  `json:"since,omitempty"` // unix seconds
}

// Compose files on the agent's machine (updates of third-party apps). Every
// path must be inside one of the folders listed in compose.roots of
// agent.yml; the agent refuses anything else.
type ComposeReadArgs struct {
	Path string `json:"path"`
}

type ComposeFile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
	SHA     string `json:"sha"` // hex sha256 of Content
}

// ComposeWriteArgs writes Files only if each one still has the SHA it was
// read with (Content is the new content). The agent keeps the old contents
// under ID until compose.forget, so compose.restore can put them back.
type ComposeWriteArgs struct {
	ID    string        `json:"id"`
	Files []ComposeFile `json:"files"`
}

// ComposeRestoreArgs puts back the files saved under ID, refusing any file
// whose current sha256 is no longer the one in After (someone changed it).
type ComposeRestoreArgs struct {
	ID    string            `json:"id"`
	After map[string]string `json:"after"`
}

type ComposeForgetArgs struct {
	ID string `json:"id"`
}

// ComposeUpArgs pulls one service's image and recreates only that service:
// docker compose -p Project --project-directory WorkingDir --env-file EnvFiles… -f Files…
// pull Service, then up -d --no-deps Service.
type ComposeUpArgs struct {
	Project    string   `json:"project"`
	WorkingDir string   `json:"workingDir"`
	Files      []string `json:"files"`
	// EnvFiles: what the app was started with (--env-file). Only an agent with
	// FeatureComposeEnv reads them.
	EnvFiles []string `json:"envFiles,omitempty"`
	Service  string   `json:"service"`
	// Retag, when reverting an update that kept the tag: put To (name:tag)
	// back on the previous image From (name@sha256:…) instead of pulling.
	Retag *ComposeRetag `json:"retag,omitempty"`
}

// ComposeSnapshotArgs: compose.snapshot copies, under ID, the folders the
// containers of Project mount inside compose.roots and its named volumes, if
// they add up to no more than MaxBytes; compose.snapshot.restore puts them
// back and starts every container of Project but those of Service.
type ComposeSnapshotArgs struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Service  string `json:"service,omitempty"`
	MaxBytes int64  `json:"maxBytes,omitempty"`
}

// NotStartedAgain is in the error of a compose.snapshot that left containers
// stopped.
const NotStartedAgain = "did not start again"

type ComposeSnapshot struct {
	Paths []string `json:"paths"`
	Bytes int64    `json:"bytes"`
	// LeftOut: the folders those containers can write to that the copy does
	// not include. Never nil: a missing field is an older agent, which does
	// not check it.
	LeftOut []string `json:"leftOut"`
	Dir     string   `json:"dir"` // where the copy is on the machine
}

type ComposeRetag struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type UnitArgs struct {
	Unit   string `json:"unit"`
	Lines  int    `json:"lines,omitempty"`
	Follow bool   `json:"follow,omitempty"`
}

// LogLine is one line of a log, streamed or returned in a batch.
type LogLine struct {
	T      int64  `json:"t"` // unix ms
	Line   string `json:"line"`
	Stream string `json:"stream,omitempty"` // stdout | stderr | journal
}

// --- Phase 4: farranest-scanner (docs/architecture/network-scanner.md) ---
//
// Scanner → hub: hello (Inventory.Role "scanner"), interfaces, scan.
// Hub → scanner: config, cmd "scan.now" (the only scanner command).

// ScanConfig is what the hub tells the scanner to do.
type ScanConfig struct {
	Subnets       []string `json:"subnets"`       // CIDRs; empty = the scanner's own private IPv4 networks
	Interval      int      `json:"interval"`      // seconds between scans (60..3600)
	DNSServer     string   `json:"dnsServer"`     // for reverse DNS; empty = system resolver
	PingTimeoutMs int      `json:"pingTimeoutMs"` // per host
}

// Interface is one of the scanner host's IPv4 networks.
type Interface struct {
	Name string `json:"name"`
	CIDR string `json:"cidr"`
	MAC  string `json:"mac"`
}

// ScanDevice is one device seen in a scan.
type ScanDevice struct {
	MAC    string `json:"mac"` // lower-case aa:bb:cc:dd:ee:ff
	IP     string `json:"ip"`
	Vendor string `json:"vendor"` // from the bundled OUI database; "" if unknown
	Random bool   `json:"random"` // locally administered bit set
	Names  struct {
		MDNS    string `json:"mdns,omitempty"`
		NetBIOS string `json:"netbios,omitempty"`
		DNS     string `json:"dns,omitempty"`
	} `json:"names"`
	RTTMs *float64 `json:"rttMs"`
	Via   []string `json:"via"` // arp, ping, neighbor, mdns, netbios
}

// ScanResult is one complete sweep.
type ScanResult struct {
	StartedAt  int64        `json:"startedAt"` // unix ms
	EndedAt    int64        `json:"endedAt"`
	Subnets    []string     `json:"subnets"`
	Interfaces []Interface  `json:"interfaces"`
	Devices    []ScanDevice `json:"devices"`
	Errors     []string     `json:"errors"`
}

// --- Phase "backups as plans": restic repositories read from Farranest ---

// ResticRepo says how to open a repository on the agent's machine. The
// password never leaves the machine: Farranest only knows the file.
type ResticRepo struct {
	// URL: rclone:<remote>:<path>, sftp:<user>@<host>:<path> or an absolute
	// local path.
	URL          string `json:"url"`
	PasswordFile string `json:"passwordFile"` // absolute path, read by root
	// Options for restic -o, from a closed list (rclone.connections).
	Options []string `json:"options,omitempty"`
	// Lock is a /run/lock file to flock while restic runs. Backups
	// and reads that use the same remote share it, so only one session at a
	// time reaches a remote that doesn't take two.
	Lock string `json:"lock,omitempty"`
}

// ResticArgs is the argument of every restic.* command.
type ResticArgs struct {
	Repo     ResticRepo `json:"repo"`
	Snapshot string     `json:"snapshot,omitempty"` // id (ls, restore)
	Path     string     `json:"path,omitempty"`     // directory to list (ls)
	Include  []string   `json:"include,omitempty"`  // paths to restore (restore)
	Unlock   bool       `json:"unlock,omitempty"`   // check: remove stale locks first
}

// ResticSnapshot is one snapshot as restic snapshots --json gives it.
type ResticSnapshot struct {
	ID       string         `json:"id"`
	ShortID  string         `json:"shortId"`
	Time     int64          `json:"time"` // unix ms
	Hostname string         `json:"hostname"`
	Tags     []string       `json:"tags,omitempty"`
	Paths    []string       `json:"paths"`
	Summary  *ResticSummary `json:"summary,omitempty"`
}

// ResticSummary is the backup summary restic ≥0.17 keeps in each snapshot.
type ResticSummary struct {
	FilesNew        int64 `json:"filesNew"`
	FilesChanged    int64 `json:"filesChanged"`
	TotalFiles      int64 `json:"totalFiles"`
	TotalBytes      int64 `json:"totalBytes"`
	DataAdded       int64 `json:"dataAdded"`
	DataAddedPacked int64 `json:"dataAddedPacked"`
	DurationMs      int64 `json:"durationMs"`
}

// ResticRepoStats is restic stats --mode raw-data plus the snapshot count.
type ResticRepoStats struct {
	TotalSize             int64   `json:"totalSize"` // on the backend
	TotalUncompressedSize int64   `json:"totalUncompressedSize"`
	CompressionRatio      float64 `json:"compressionRatio"`
	Snapshots             int     `json:"snapshots"`
}

// ResticLsMax is how many entries of a folder an agent sends. restic.ls
// answers a plain list: the hub takes one this long as cut, whatever the age
// of the agent.
const ResticLsMax = 2000

// ResticNode is one entry of restic ls.
type ResticNode struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // dir | file | symlink | …
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // unix ms
}

// ResticCheck is the result of restic check (and of unlock, when asked).
type ResticCheck struct {
	OK       bool   `json:"ok"`
	Unlocked bool   `json:"unlocked,omitempty"`
	Output   string `json:"output"` // last lines, untrusted
}

// ResticInit says what restic.init found. Anything else (network,
// permissions, no password file) is an error, never one of these.
type ResticInit struct {
	State string `json:"state"` // ResticCreated | ResticExists | ResticWrongKey | ResticUnopened
	// Detail is why it could not be opened (ResticUnopened), untrusted.
	Detail string `json:"detail,omitempty"`
}

const (
	ResticCreated  = "created"
	ResticUnopened = "unopened"  // created, but it could not be opened afterwards
	ResticExists   = "exists"    // nothing was touched
	ResticWrongKey = "wrong_key" // exists, with another password; nothing was touched
)

// ResticRestore is where a restore went: always a new folder under
// /var/restores, never over the original files.
type ResticRestore struct {
	Target string `json:"target"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
}
