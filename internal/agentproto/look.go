package agentproto

// Look commands: what the hub may read inside a machine to find out why
// something fails. They only read, their arguments are typed and checked by the
// agent, and each has a time and a size cap. The owner of the machine turns them
// off with allow.look in agent.yml. Secrets are hidden (as redact.Masked) on
// the machine, before anything leaves it; what is left is text from outside.

// FeatureLook: the agent answers the look.* commands. FeatureLookOff: it could,
// but allow.look is false in its agent.yml.
const (
	FeatureLook    = "look"
	FeatureLookOff = "look.off"
)

// Limits both sides know.
const (
	MaxLookLines   = 2000
	MaxLookText    = 200       // characters of LookLogsArgs.Text
	MaxLookFile    = 256 << 10 // bytes of a configuration file or unit definition
	MaxLookMessage = 4 << 10   // bytes of one log line
)

// LookLogsArgs asks for the newest lines that match everything given.
type LookLogsArgs struct {
	// Source: "unit" (with Unit), "container" (with Container), "kernel" or
	// "system" (the whole journal).
	Source    string `json:"source"`
	Unit      string `json:"unit,omitempty"`
	Container string `json:"container,omitempty"`
	Since     int64  `json:"since,omitempty"` // unix ms
	Until     int64  `json:"until,omitempty"` // unix ms
	// Boot: "" any, "current" or "previous". Not for containers.
	Boot string `json:"boot,omitempty"`
	// Priority: this one or worse, by journald's names (emerg… debug). Not for containers.
	Priority string `json:"priority,omitempty"`
	Text     string `json:"text,omitempty"`  // contained in the line, ignoring case
	Lines    int    `json:"lines,omitempty"` // default 200
}

type LookLogs struct {
	Lines []LookLine `json:"lines"` // oldest first
	// Truncated: a limit was reached, so older lines may match too.
	Truncated bool   `json:"truncated"`
	Note      string `json:"note,omitempty"`
}

type LookLine struct {
	T        int64  `json:"t"`                  // unix ms
	Stream   string `json:"stream,omitempty"`   // stdout | stderr
	Priority string `json:"priority,omitempty"` // journald's name
	Unit     string `json:"unit,omitempty"`
	Process  string `json:"process,omitempty"`
	Line     string `json:"line"`
}

type LookProcesses struct {
	Total    int    `json:"total"`
	Cores    int    `json:"cores"`
	MemBytes uint64 `json:"memBytes"` // the machine's
	// The ones using most of each, and the ones stuck waiting for a disk or a
	// network mount (state D).
	ByCPU    []LookProcess `json:"byCpu"`
	ByMemory []LookProcess `json:"byMemory"`
	Blocked  []LookProcess `json:"blocked"`
}

type LookProcess struct {
	PID       int     `json:"pid"`
	Name      string  `json:"name"`
	User      string  `json:"user"`
	State     string  `json:"state"`  // R, S, D, Z, T…
	CPUPct    float64 `json:"cpuPct"` // of one core, over a second
	MemBytes  uint64  `json:"memBytes"`
	Started   int64   `json:"started,omitempty"` // unix ms
	Command   string  `json:"command,omitempty"`
	Unit      string  `json:"unit,omitempty"`
	Container string  `json:"container,omitempty"` // id; the hub puts the name
}

type LookDisk struct {
	Filesystems []LookFilesystem `json:"filesystems"`
	Truncated   bool             `json:"truncated"`
}

type LookFilesystem struct {
	Mount  string `json:"mount"`
	Device string `json:"device"`
	Type   string `json:"type"`
	// State: "ok"; "timeout" (it does not answer: a network mount whose
	// server is gone); "error"; "unmounted" (in fstab, not mounted); "idle"
	// (an automount nobody uses now).
	State      string `json:"state"`
	Error      string `json:"error,omitempty"`
	ReadOnly   bool   `json:"readOnly,omitempty"`
	Network    bool   `json:"network,omitempty"`
	TotalBytes uint64 `json:"totalBytes"`
	UsedBytes  uint64 `json:"usedBytes"`
	FreeBytes  uint64 `json:"freeBytes"`
	Inodes     uint64 `json:"inodes"` // 0: this filesystem has no fixed number
	InodesUsed uint64 `json:"inodesUsed"`
}

type LookUsageArgs struct {
	Path string `json:"path"`
}

// LookUsage is what takes the space under Path, without leaving its filesystem.
type LookUsage struct {
	Path      string `json:"path"`
	Mount     string `json:"mount"`
	Bytes     uint64 `json:"bytes"`     // counted under Path
	UsedBytes uint64 `json:"usedBytes"` // of the whole filesystem
	// Folders up to three levels down, each with all it holds, and the largest files.
	Folders []LookSize `json:"folders"`
	Files   []LookSize `json:"files"`
	// Deleted are files already deleted that a process of this machine keeps
	// open: their space is not back yet.
	Deleted []LookDeleted `json:"deleted"`
	Unread  int           `json:"unread"` // folders the agent could not open
	// Truncated: too many files; the sizes are what was counted until then.
	Truncated bool `json:"truncated"`
	// Note: what could not be looked at, and why.
	Note string `json:"note,omitempty"`
}

type LookSize struct {
	Path  string `json:"path"`
	Bytes uint64 `json:"bytes"`
}

type LookDeleted struct {
	Path      string `json:"path"`
	Bytes     uint64 `json:"bytes"`
	PID       int    `json:"pid"`
	Process   string `json:"process"`
	Container string `json:"container,omitempty"`
}

type LookUnitsArgs struct {
	// State: "" or an active state ("failed", "active"…).
	State string `json:"state,omitempty"`
	// Type: "" (services, timers, sockets, mounts, automounts and paths) or one suffix.
	Type string `json:"type,omitempty"`
}

type LookUnits struct {
	Units     []LookUnitRow `json:"units"`
	Truncated bool          `json:"truncated"`
}

type LookUnitRow struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Load        string `json:"load"`
	Active      string `json:"active"`
	Sub         string `json:"sub"`
	Enabled     string `json:"enabled,omitempty"` // enabled, disabled, static, masked…
	// Of a timer.
	Next     int64  `json:"next,omitempty"` // unix ms
	Last     int64  `json:"last,omitempty"`
	Triggers string `json:"triggers,omitempty"`
}

type LookUnitArgs struct {
	Unit string `json:"unit"`
}

type LookUnit struct {
	LookUnitRow
	// Properties, by systemd's names: Result, ExecMainStatus, NRestarts…
	Properties map[string]string `json:"properties"`
	Links      []LookUnitLink    `json:"links"`
	Files      []LookFile        `json:"files"`
	Truncated  bool              `json:"truncated"` // more links or files than told
}

// LookUnitLink is a unit this one depends on, or that depends on it.
type LookUnitLink struct {
	Relation string `json:"relation"` // Requires, Wants, After, RequiredBy…
	Name     string `json:"name"`
	Load     string `json:"load,omitempty"`
	Active   string `json:"active,omitempty"`
}

type LookPorts struct {
	Ports     []LookPort `json:"ports"`
	Truncated bool       `json:"truncated"`
}

type LookPort struct {
	Proto     string `json:"proto"` // tcp | udp
	Address   string `json:"address"`
	Port      int    `json:"port"`
	PID       int    `json:"pid,omitempty"`
	Process   string `json:"process,omitempty"`
	Unit      string `json:"unit,omitempty"`
	Container string `json:"container,omitempty"`
}

type LookContainerArgs struct {
	Container string `json:"container"`
}

type LookContainer struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Image        string   `json:"image"`
	State        string   `json:"state"`
	ExitCode     int      `json:"exitCode"`
	OOMKilled    bool     `json:"oomKilled"`
	Error        string   `json:"error,omitempty"` // Docker's, when it could not start
	StartedAt    string   `json:"startedAt,omitempty"`
	FinishedAt   string   `json:"finishedAt,omitempty"`
	RestartCount int      `json:"restartCount"`
	Restart      string   `json:"restart"` // no, always, unless-stopped, on-failure[:n]
	User         string   `json:"user,omitempty"`
	WorkingDir   string   `json:"workingDir,omitempty"`
	Command      string   `json:"command,omitempty"` // with its entrypoint
	Privileged   bool     `json:"privileged"`
	ReadOnly     bool     `json:"readOnly"`
	MemoryLimit  int64    `json:"memoryLimit,omitempty"`
	NetworkMode  string   `json:"networkMode,omitempty"`
	EnvNames     []string `json:"envNames"` // never their values…
	// …except the ones that name another service, reduced to host and port.
	EnvHints []EnvHint   `json:"envHints"`
	Mounts   []LookMount `json:"mounts"`
	Health   *LookHealth `json:"health"`
	Events   []LookEvent `json:"events"` // of the last day, oldest first
	// The oldest event Docker still has of the whole machine in the last day, in
	// ms: of before it, Events knows nothing. Older agents do not send it.
	EventsSince int64  `json:"eventsSince,omitempty"`
	Note        string `json:"note,omitempty"`
}

type LookMount struct {
	Type string `json:"type"` // bind, volume, tmpfs
	Name string `json:"name,omitempty"`
	// Not «Source»: the hub cuts that one down to a name.
	HostPath string `json:"source"`
	Target   string `json:"target"`
	RW       bool   `json:"rw"`
}

type LookHealth struct {
	Status  string            `json:"status"`
	Failing int               `json:"failing"` // in a row
	Test    string            `json:"test,omitempty"`
	Checks  []LookHealthCheck `json:"checks"`
}

type LookHealthCheck struct {
	At       string `json:"at"`
	ExitCode int    `json:"exitCode"`
	Output   string `json:"output"`
}

type LookEvent struct {
	At       int64  `json:"at"` // unix ms
	Action   string `json:"action"`
	ExitCode string `json:"exitCode,omitempty"`
}

// LookFilesArgs names an app by one of its containers. An agent that reads
// Docker finds out by itself what files the app declares. One that does not (on
// the hub's own host) takes Compose and Mounts from the hub, and then only
// inside its compose.roots.
type LookFilesArgs struct {
	Container string   `json:"container"`
	Compose   []string `json:"compose,omitempty"`
	Mounts    []string `json:"mounts,omitempty"`
	Path      string   `json:"path,omitempty"` // of look.file: one that look.files lists
}

type LookFiles struct {
	Files     []LookFile `json:"files"`   // without content
	Skipped   []string   `json:"skipped"` // what was not looked into, and why
	Truncated bool       `json:"truncated"`
}

type LookFile struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"` // compose | env | config | unit
	Bytes    int64  `json:"bytes"`
	Modified int64  `json:"modified,omitempty"` // unix ms
	Content  string `json:"content,omitempty"`  // with its secrets hidden
	// Version changes with any write to the file. It says nothing of what is in it.
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}
