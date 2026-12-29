package httpapi

import (
	"net/http"

	"github.com/farravid/farranest/internal/caller"
)

// Route is one API operation. The mux, the OpenAPI document and the tests are
// built from the same list, so a route can't be served without being
// documented (docs/architecture/api.md).
type Route struct {
	Method, Path string
	// Scopes: any one of them is enough. Empty means any signed-in caller,
	// unless Public or PersonOnly.
	Scopes     []string
	PersonOnly bool // a person's session, never an API key
	Public     bool // no authentication at all
	Tag        string
	Summary    string
	// OperationID is the stable name tools and generated clients use.
	OperationID string
	// Request and Response name component schemas ("Service", "[]Service",
	// "Object"); empty means none.
	Request, Response string
	// Destructive routes requested by an API key wait for a person's approval.
	Destructive bool
	// destructiveIf: the request waits like a Destructive one only when it
	// says true (a task change that can delete backups for good).
	destructiveIf func(*http.Request) bool
	// Remediation routes record a fix attempt when they carry X-Farranest-Incident.
	Remediation bool
	// Acts routes change the homelab itself (containers, units, images,
	// commits): FARRANEST_READ_ONLY refuses them.
	Acts bool
	// Stream routes (SSE, WebSocket, downloads) can't run through Do.
	Stream bool
	// Upload routes take a multipart/form-data body with one "file" field.
	Upload bool
	// ContentType of the response when it isn't JSON.
	ContentType string

	// Exactly one of these: Handle for other packages, h for this one, raw
	// for public routes that need nothing from the guard.
	Handle func(w http.ResponseWriter, r *http.Request, c caller.Caller)
	h      handler
	raw    http.HandlerFunc
}

func (rt Route) pattern() string { return rt.Method + " " + rt.Path }

// AddRoutes registers routes from other packages (runbooks, MCP). Call it
// before Handler(); they are served and documented like the rest.
func (s *Server) AddRoutes(rs ...Route) {
	s.extra = append(s.extra, rs...)
}

// Routes is every operation this server serves, in documentation order.
func (s *Server) Routes() []Route {
	rs := s.coreRoutes()
	if s.HandsOff != nil {
		rs = append(rs, s.handsOffRoutes()...)
	}
	if s.Fleet != nil {
		rs = append(rs, s.fleetRoutes()...)
		rs = append(rs, s.backupRoutes()...)
		rs = append(rs, s.taskRoutes()...)
		rs = append(rs, s.repoRoutes()...)
	}
	rs = append(rs, s.phase3Routes()...)
	rs = append(rs, s.aiConnRoutes()...)
	rs = append(rs, s.importRoutes()...)
	if s.Knowledge != nil {
		rs = append(rs, s.knowledgeRoutes()...)
	}
	if s.Memory != nil {
		rs = append(rs, s.memoryRoutes()...)
	}
	if s.Network != nil {
		rs = append(rs, s.networkRoutes()...)
	}
	if s.Updates != nil {
		rs = append(rs, s.updatesRoutes()...)
	}
	if s.Agents != nil {
		rs = append(rs, s.agentRoutes()...)
	}
	if s.Map != nil {
		rs = append(rs, s.mapRoutes()...)
	}
	if s.Outside != nil {
		rs = append(rs, s.outsideRoutes()...)
	}
	if s.HouseReview != nil {
		rs = append(rs, s.houseReviewRoutes()...)
	}
	if s.Backup != nil {
		rs = append(rs, s.selfBackupRoutes()...)
	}
	if s.ConfigFile != nil {
		rs = append(rs, s.configFileRoutes()...)
	}
	if s.Proxmox != nil {
		rs = append(rs, s.proxmoxRoutes()...)
	}
	if s.StatusPage != nil {
		rs = append(rs, s.statusPageRoutes()...)
	}
	return append(rs, s.extra...)
}

func r(method, path, tag, op, summary string, scopes ...string) Route {
	return Route{Method: method, Path: "/api/v1" + path, Tag: tag, OperationID: op, Summary: summary, Scopes: scopes}
}

func (rt Route) with(h handler) Route            { rt.h = h; return rt }
func (rt Route) io(req, resp string) Route       { rt.Request, rt.Response = req, resp; return rt }
func (rt Route) public(h http.HandlerFunc) Route { rt.Public, rt.raw = true, h; return rt }
func (rt Route) person() Route                   { rt.PersonOnly = true; return rt }
func (rt Route) destructive() Route              { rt.Destructive = true; return rt }
func (rt Route) destructiveWhen(f func(*http.Request) bool) Route {
	rt.destructiveIf = f
	return rt
}
func (rt Route) remediation() Route     { rt.Remediation = true; return rt }
func (rt Route) upload() Route          { rt.Upload = true; return rt }
func (rt Route) acts() Route            { rt.Acts = true; return rt }
func (rt Route) stream(ct string) Route { rt.Stream, rt.ContentType = true, ct; return rt }

func (s *Server) coreRoutes() []Route {
	return []Route{
		r("GET", "/healthz", "System", "healthz", "Checks that Farranest and its database respond").public(s.healthz).io("", "Object"),
		r("GET", "/bootstrap", "System", "bootstrap", "Initial state for the web: wizard, session, CSRF, demo mode").public(s.bootstrap).io("", "Bootstrap"),
		r("GET", "/openapi.json", "System", "openapi", "This OpenAPI 3.1 specification").public(s.openapi).io("", "Object"),
		r("POST", "/setup/admin", "Access", "setupAdmin", "Creates the admin account (first time only)").public(s.setupAdmin).io("SetupAdmin", "Login"),
		r("POST", "/setup/complete", "Access", "setupComplete", "Marks the first-run wizard as finished", "admin").with(s.setupComplete).io("", "Object"),
		r("POST", "/auth/login", "Access", "login", "Signs in with username, password and TOTP").public(s.login).io("LoginRequest", "Login"),
		r("POST", "/auth/logout", "Access", "logout", "Closes the current session").person().with(s.logout).io("", "Object"),
		r("GET", "/auth/oidc/start", "Access", "oidcStart", "Starts the OIDC sign-in (redirect)").public(s.oidcStart).stream("text/html"),
		r("GET", "/auth/oidc/callback", "Access", "oidcCallback", "Return from the OIDC provider (redirect)").public(s.oidcCallback).stream("text/html"),

		r("PATCH", "/account", "Account", "accountPatch", "Changes your account's language and theme").person().with(s.accountPatch).io("AccountPatch", "User"),
		r("POST", "/account/password", "Account", "accountPassword", "Changes your password and closes your other sessions").person().with(s.accountPassword).io("PasswordChange", "Object"),
		r("POST", "/account/totp/begin", "Account", "totpBegin", "Starts turning on two-step verification").person().with(s.totpBegin).io("", "TOTPBegin"),
		r("POST", "/account/totp/confirm", "Account", "totpConfirm", "Confirms two-step verification with a code").person().with(s.totpConfirm).io("TOTPCode", "User"),
		r("POST", "/account/totp/disable", "Account", "totpDisable", "Turns off two-step verification").person().with(s.totpDisable).io("PasswordOnly", "User"),
		r("GET", "/account/sessions", "Account", "sessionsList", "Lists your open sessions").person().with(s.sessionsList).io("", "[]Session"),
		r("DELETE", "/account/sessions/{id}", "Account", "sessionRevoke", "Closes one of your sessions").person().with(s.sessionRevoke).io("", "Object"),
		r("GET", "/account/overview", "Account", "overviewLayoutGet", "Which Overview sections you see and in what order").person().with(s.overviewLayoutGet).io("", "OverviewLayout"),
		r("PUT", "/account/overview", "Account", "overviewLayoutPut", "Saves which Overview sections you see and in what order; missing ones are added at the end").person().with(s.overviewLayoutPut).io("OverviewLayoutInput", "OverviewLayout"),
		r("DELETE", "/account/overview", "Account", "overviewLayoutReset", "Goes back to the default Overview sections").person().with(s.overviewLayoutReset).io("", "OverviewLayout"),

		r("GET", "/users", "Users", "usersList", "Lists the users", "admin").with(s.usersList).io("", "[]User"),
		r("POST", "/users", "Users", "usersCreate", "Creates a user with their permissions", "admin").person().with(s.usersCreate).io("UserCreate", "User"),
		r("DELETE", "/users/{id}", "Users", "usersDelete", "Deletes a user", "admin").person().with(s.usersDelete).io("", "Object"),

		r("GET", "/apikeys", "Keys", "keysList", "Lists the API keys", "admin").with(s.keysList).io("", "[]ApiKey"),
		r("POST", "/apikeys", "Keys", "keysCreate", "Creates an API key; the token is shown only once", "admin").person().with(s.keysCreate).io("ApiKeyCreate", "ApiKeyCreated"),
		r("DELETE", "/apikeys/{id}", "Keys", "keysDelete", "Revokes an API key", "admin").person().with(s.keysDelete).io("", "Object"),

		r("GET", "/services", "Services", "servicesList", "Lists the Home services with their state (?q= in the name, address or group; ?archived=1 also the archived; ?state=archived only those)", "read").with(s.servicesList).io("", "[]Service"),
		r("POST", "/services", "Services", "servicesCreate", "Adds a service by hand", "admin").with(s.servicesCreate).io("ServiceInput", "Service"),
		r("PATCH", "/services/{id}", "Services", "servicesPatch", "Edits a service", "admin").with(s.servicesPatch).io("ServiceInput", "Service"),
		r("POST", "/services/{id}/archive", "Services", "servicesArchive", "Archives a service and its monitors: it leaves Overview, nothing is deleted", "admin").with(s.servicesArchive).io("", "Service"),
		r("POST", "/services/{id}/unarchive", "Services", "servicesUnarchive", "Unarchives a service and the monitors that were archived with it", "admin").with(s.servicesUnarchive).io("", "Service"),
		r("GET", "/services/{id}/image", "Services", "servicesImage", "The image a person gave a service (its address is in image, in the list)", "read").with(s.serviceImageGet).stream("image/*"),
		r("POST", "/services/{id}/image", "Services", "servicesImageSet", "Gives a service an image of its own instead of its icon (multipart field \"file\": SVG, PNG, JPEG or WebP, up to 256 KB)", "admin").upload().with(s.serviceImageSet).io("", "ServiceImage"),
		r("DELETE", "/services/{id}/image", "Services", "servicesImageDelete", "Removes a service's own image: it goes back to its icon", "admin").with(s.serviceImageDelete).io("", "Object"),
		r("DELETE", "/services/{id}", "Services", "servicesDelete", "Removes a service from Overview (with a key, waits for approval)", "destructive").with(s.servicesDelete).destructive().io("", "Object"),
		r("GET", "/discovered", "Discovery", "discoveredList", "Discovered services still pending (?q= in the name or address)", "read").with(s.discoveredList).io("", "[]Discovered"),
		r("POST", "/discovered/{id}/accept", "Discovery", "discoveredAccept", "Adds a discovered service", "admin").with(s.discoveredAccept).io("Object", "Service"),
		r("POST", "/discovered/{id}/dismiss", "Discovery", "discoveredDismiss", "Dismisses a discovered service for good", "admin").with(s.discoveredDismiss).io("", "Object"),
		r("POST", "/discovery/scan", "Discovery", "discoveryScan", "Looks for new services now", "admin").with(s.discoveryScan).io("", "Object"),
		r("GET", "/ignored", "Discovery", "ignoredList", "What Farranest does not add again because a person removed it: services, containers and thresholds (?q= in the name or machine)", "read").with(s.ignoredList).io("", "[]Ignored"),
		r("POST", "/ignored/stop", "Discovery", "ignoredStop", "Stops ignoring one: Farranest adds it again when it finds it", "admin").with(s.ignoredStop).io("IgnoredInput", "Ignored"),
		r("GET", "/discovery/providers", "Discovery", "providersList", "Discovery sources and their state", "read").with(s.providersList).io("", "[]DiscoveryProvider"),
		r("PUT", "/discovery/providers/{kind}", "Discovery", "providersPut", "Turns on or configures a discovery source", "admin").person().with(s.providersPut).io("DiscoveryProviderInput", "DiscoveryProvider"),

		r("GET", "/monitors", "Monitors", "monitorsList", "Lists the monitors with their state (?q= in the name, address or group; ?state=active, paused, archived or any; ?all=1 also Farranest's own; ?archived=1 also the archived)", "read").with(s.monitorsList).io("", "[]Monitor"),
		r("POST", "/monitors", "Monitors", "monitorsCreate", "Creates a monitor", "admin").with(s.monitorsCreate).io("MonitorInput", "Monitor"),
		r("GET", "/monitors/{id}", "Monitors", "monitorsGet", "A monitor", "read").with(s.monitorsGet).io("", "Monitor"),
		r("PATCH", "/monitors/{id}", "Monitors", "monitorsPatch", "Edits a monitor", "admin").with(s.monitorsPatch).io("MonitorInput", "Monitor"),
		r("DELETE", "/monitors/{id}", "Monitors", "monitorsDelete", "Deletes a monitor and its history (with a key, waits for approval)", "destructive").with(s.monitorsDelete).destructive().io("", "Object"),
		r("POST", "/monitors/{id}/pause", "Monitors", "monitorsPause", "Pauses or resumes a monitor", "admin").with(s.monitorsPause).io("PauseInput", "Monitor"),
		r("POST", "/monitors/{id}/archive", "Monitors", "monitorsArchive", "Archives a monitor: it stops being checked and alerting, its history is kept", "admin").with(s.monitorsArchive).io("", "Monitor"),
		r("POST", "/monitors/{id}/unarchive", "Monitors", "monitorsUnarchive", "Unarchives a monitor", "admin").with(s.monitorsUnarchive).io("", "Monitor"),
		r("POST", "/monitors/{id}/check", "Monitors", "monitorsCheck", "Checks a monitor now", "read").with(s.monitorsCheck).io("", "Heartbeat"),
		r("GET", "/monitors/{id}/history", "Monitors", "monitorsHistory", "Latency and state history (24h, 7d, 30d, 1y)", "read").with(s.monitorsHistory).io("", "History"),
		r("GET", "/monitors/heartbeats", "Monitors", "monitorsHeartbeatsAll", "Latest checks of every monitor, keyed by monitor id (?limit=, default 90; ?all=1 and ?archived=1 as in /monitors)", "read").with(s.monitorsHeartbeatsAll).io("", "Object"),
		r("GET", "/monitors/{id}/heartbeats", "Monitors", "monitorsHeartbeats", "Latest checks", "read").with(s.monitorsHeartbeats).io("", "[]Heartbeat"),
		r("GET", "/uptime/summary", "Monitors", "uptimeSummary", "State summary", "read").with(s.uptimeSummary).io("", "UptimeSummary"),
		r("GET", "/push/{token}", "Monitors", "pushGet", "Signal from a push monitor (no session: the token is the credential)").public(s.push).io("", "Object"),
		r("POST", "/push/{token}", "Monitors", "pushPost", "Signal from a push monitor (no session: the token is the credential)").public(s.push).io("", "Object"),

		r("GET", "/incidents", "Incidents", "incidentsList", "Lists the incidents (?monitorId= or ?machineId= to filter)", "read").with(s.incidentsList).io("", "[]Incident"),
		r("GET", "/incidents/{id}", "Incidents", "incidentGet", "An incident with context: monitor, service, checks, logs (with \"logs\") and fix attempts", "read").with(s.incidentGet).io("", "IncidentDetail"),
		r("POST", "/incidents/{id}/ack", "Incidents", "incidentAck", "Acknowledges an open incident: people get no more notices about it until it resolves", "restart", "admin").with(s.incidentAck).io("", "Incident"),
		r("DELETE", "/incidents/{id}/ack", "Incidents", "incidentUnack", "Takes back an acknowledgement", "restart", "admin").with(s.incidentUnack).io("", "Incident"),
		r("POST", "/incidents/{id}/silence", "Incidents", "incidentSilence", "Silences an open incident for some minutes (0 lifts it)", "restart", "admin").with(s.incidentSilence).io("Object", "Incident"),

		r("GET", "/maintenance", "Maintenance", "maintenanceList", "Maintenance windows", "read").with(s.maintenanceList).io("", "[]Maintenance"),
		r("POST", "/maintenance", "Maintenance", "maintenanceCreate", "Opens or schedules a maintenance window", "restart", "admin").with(s.maintenanceCreate).remediation().io("MaintenanceInput", "Maintenance"),
		r("DELETE", "/maintenance/{id}", "Maintenance", "maintenanceDelete", "Closes or cancels a maintenance window", "restart", "admin").with(s.maintenanceDelete).io("", "Object"),

		r("GET", "/settings", "Settings", "settingsGet", "Settings (without secrets)", "read").with(s.settingsGet).io("", "Settings"),
		r("PUT", "/settings/{section}", "Settings", "settingsPut", "Changes a settings section", "admin").person().with(s.settingsPut).io("Object", "Settings"),
		r("GET", "/settings/notifications", "Settings", "notificationsGet", "Notification settings (without secrets; the ntfy topic receives the approve buttons, so people only)", "admin").person().with(s.notificationsGet).io("", "NotificationSettings"),
		r("PUT", "/settings/notifications", "Settings", "notificationsPut", "Changes the notification settings", "admin").person().with(s.notificationsPut).io("NotificationSettings", "NotificationSettings"),
		r("POST", "/settings/notifications/preview", "Settings", "notificationsPreview", "Renders a message template over a sample outage", "admin").person().with(s.notificationsPreview).io("Object", "Object"),
		r("GET", "/settings/notifications/report", "Settings", "notificationsReport", "The monthly report as it would be sent now, and whether any channel would get it", "admin").person().with(s.notificationsReport).io("", "MonthlyReport"),
		r("POST", "/settings/notifications/test", "Settings", "notificationsTest", "Sends a test notification", "admin").with(s.notificationsTest).io("Object", "Object"),
		r("GET", "/system/new-version", "System", "newVersion", "Whether a newer Farranest release exists (only when the check is on in Settings › Outgoing connections)", "read").with(s.newVersion).io("", "NewVersion"),
		r("GET", "/metrics", "System", "metrics", "Prometheus metrics in the text exposition format (off until turned on in Settings; a key with \"read\" as a bearer token)", "read").with(s.metrics).stream("text/plain"),
		r("GET", "/outbound", "Settings", "outboundList", "Every destination Farranest connects to and why", "read").with(s.outboundList).io("", "[]Outbound"),

		r("GET", "/widgets/weather", "Widgets", "widgetWeather", "Weather", "read").with(s.widgetWeather).io("", "Object"),
		r("GET", "/widgets/machines", "Widgets", "widgetMachines", "Machines summary for Home", "read").with(s.widgetMachines).io("", "Object"),

		r("GET", "/containers/{id}/logs", "Containers", "containerLogs", "Latest log lines of a container (untrusted data)", "logs").with(s.containerLogs).io("", "LogLines"),

		r("GET", "/diagnose", "Incidents", "diagnose", "What a person would look at first when something fails, in one call: give one of monitor=, container=, machine= or incident= (untrusted data; what you can't read is listed in unread)", "read").with(s.diagnose).io("", "FailureReport"),

		r("GET", "/audit", "Audit", "auditList", "Audit log, newest first (limit, before; filters target=monitor:12 or monitor, action=monitor.update or monitor, q= in the summary, since= and until= a day or a moment, id=)", "read").with(s.auditList).io("", "[]AuditEntry"),
		r("POST", "/audit/{id}/undo", "Audit", "auditUndo", "Undoes an action from the audit log", "admin").person().with(s.auditUndo).io("", "Object"),

		r("GET", "/events", "Events", "events", "Live events (SSE): monitor, heartbeat, incident, machine, container, review, approval…", "read").with(s.events).stream("text/event-stream"),
	}
}

func (s *Server) fleetRoutes() []Route {
	return []Route{
		r("GET", "/machines", "Machines", "machinesList", "Lists the machines", "read").with(s.machinesList).io("", "[]Machine"),
		r("GET", "/machines/{id}", "Machines", "machinesGet", "A machine", "read").with(s.machinesGet).io("", "Machine"),
		r("PATCH", "/machines/{id}", "Machines", "machinesPatch", "Changes a machine's name or \"powered on\" flag", "admin").with(s.machinesPatch).io("MachinePatch", "Machine"),
		r("GET", "/machines/{id}/metrics", "Machines", "machinesMetrics", "Metric series (range, metrics)", "read").with(s.machinesMetrics).io("", "MetricSeries"),
		r("GET", "/machines/{id}/smart", "Machines", "machinesSmart", "Disk health (SMART) with its history (range=24h|7d|30d|1y)", "read").with(s.machinesSmart).io("", "SmartView"),
		r("GET", "/machines/{id}/thresholds", "Machines", "thresholdsGet", "A machine's thresholds", "read").with(s.thresholdsGet).io("", "[]Threshold"),
		r("PUT", "/machines/{id}/thresholds", "Machines", "thresholdsPut", "Replaces a machine's thresholds", "admin").with(s.thresholdsPut).io("[]Threshold", "[]Threshold"),
		r("GET", "/machines/{id}/units", "Machines", "unitsList", "Watched systemd units", "read").with(s.unitsList).io("", "[]Unit"),
		r("GET", "/machines/{id}/units/{unit}/logs", "Machines", "unitLogs", "Journal of a unit (untrusted data)", "logs").with(s.unitLogs).io("", "LogLines"),
		r("POST", "/machines/{id}/units/{unit}/restart", "Machines", "unitRestart", "Restarts a unit from the agent's closed list", "restart").acts().with(s.unitRestart).remediation().io("", "Object"),
		r("GET", "/machines/{id}/logs", "Machines", "machineLogs", "Searches a machine's journal: unit= or kernel=1 (everything without them), since, until (a time, or how long ago: 6h), boot=current|previous, priority, q, lines. Secrets are hidden (untrusted data)", "logs").with(s.machineLogs).io("", "LookLogs"),
		r("GET", "/machines/{id}/processes", "Machines", "machineProcesses", "Processes using most CPU and memory, and those stuck waiting for a disk (untrusted data)", "logs").with(s.machineProcesses).io("", "LookProcesses"),
		r("GET", "/machines/{id}/storage", "Machines", "machineStorage", "Every mount with its space and inodes, and the ones that are down", "read").with(s.machineStorage).io("", "LookDisk"),
		r("GET", "/machines/{id}/storage/usage", "Machines", "machineStorageUsage", "What takes the space under a folder (path=), and deleted files still open (untrusted data)", "logs").with(s.machineStorageUsage).io("", "LookUsage"),
		r("GET", "/machines/{id}/systemd", "Machines", "machineSystemd", "All systemd units, watched or not, with the timers' times (state=, type=)", "read").with(s.machineSystemd).io("", "LookUnits"),
		r("GET", "/machines/{id}/systemd/{unit}", "Machines", "machineSystemdUnit", "A unit's state, dependencies and definition, with its secrets hidden (untrusted data)", "logs").with(s.machineSystemdUnit).io("", "LookUnit"),
		r("GET", "/machines/{id}/ports", "Machines", "machinePorts", "Listening ports and the process, unit or container behind each", "read").with(s.machinePorts).io("", "LookPorts"),
		r("POST", "/machines/{id}/check", "Machines", "machineCheck", "Makes one network check from the machine (http, tcp, ping, dns), if its agent.yml allows checks", "admin").with(s.machineCheck).io("CheckOnce", "CheckOnceResult"),
		r("POST", "/machines/{id}/command/preview", "Machines", "machineCommandPreview", "What a person has to know to approve a command: the machine, the user that runs it, its SHA-256, what can't be seen in it written out and what is marked as hands off there. Runs nothing", "admin").with(s.machineCommandPreview).io("CommandInput", "CommandPreview"),
		r("POST", "/machines/{id}/command", "Machines", "machineCommand", "Runs a command that a person has just approved, in the chat or among what waits for them. Called directly it is always refused, whoever asks: the approval has to be in Farranest's own records", "admin").acts().with(s.machineCommand).io("CommandInput", "CommandRun"),
		r("POST", "/machines/{id}/command/stop", "Machines", "machineCommandStop", "Stops the approved command that is running on the machine, and all it started", "admin").person().with(s.machineCommandStop).io("", "Object"),
		r("POST", "/machines/{id}/approve", "Machines", "machineApprove", "Trusts a pending machine", "admin").person().with(s.machineApprove).io("", "Object"),
		r("POST", "/machines/{id}/reject", "Machines", "machineReject", "Rejects a pending machine", "admin").person().with(s.machineReject).io("", "Object"),
		r("POST", "/machines/{id}/docker/prune", "Machines", "dockerPrune", "Prunes unused images or the build cache on Farranest's host (with a key, waits for approval)", "destructive").acts().with(s.dockerPrune).destructive().io("PruneInput", "PruneResult"),
		r("POST", "/agents/enroll", "Agents", "agentsEnroll", "Creates an enrollment token and the install commands", "admin").person().with(s.agentsEnroll).io("", "Enrollment"),
		r("GET", "/agent/ws", "Agents", "agentWS", "The agent's encrypted channel (WebSocket; the hello says who it is)").public(s.Fleet.ServeWS).stream("application/octet-stream"),
		r("GET", "/agent/install.sh", "Agents", "agentInstallSh", "Agent install script for Linux").public(s.agentScript).stream("text/plain"),
		r("GET", "/agent/install.ps1", "Agents", "agentInstallPs1", "Agent install script for Windows").public(s.agentScript).stream("text/plain"),
		r("GET", "/agent/download/{platform}", "Agents", "agentDownload", "Agent binary (linux-amd64, linux-arm64, windows-amd64)").public(s.agentDownload).stream("application/octet-stream"),
		r("GET", "/containers", "Containers", "containersList", "Lists the containers (machine= to filter)", "read").with(s.containersList).io("", "[]Container"),
		r("GET", "/containers/{id}", "Containers", "containersGet", "A container", "read").with(s.containersGet).io("", "Container"),
		r("GET", "/containers/{id}/logs/stream", "Containers", "containerLogStream", "Live logs (SSE, untrusted data)", "logs").with(s.containerLogStream).stream("text/event-stream"),
		r("GET", "/containers/{id}/logs/search", "Containers", "containerLogSearch", "Searches a container's log: since, until (a time, or how long ago: 6h), q, lines. Secrets are hidden (untrusted data)", "logs").with(s.containerLogSearch).io("", "LookLogs"),
		r("GET", "/containers/{id}/detail", "Containers", "containerDetail", "A container's mounts, command, user, restart policy, last health checks and events (untrusted data)", "logs").with(s.containerDetail).io("", "LookContainer"),
		r("GET", "/containers/{id}/files", "Containers", "containerFiles", "Compose, .env and configuration files the container's app declares", "logs").with(s.containerFiles).io("", "LookFiles"),
		r("GET", "/containers/{id}/files/content", "Containers", "containerFile", "One of those files (path=), with its secrets hidden (untrusted data)", "logs").with(s.containerFile).io("", "LookFile"),
		r("POST", "/containers/{id}/files/preview", "Containers", "containerFilePreview", "What replacing a text in one of those files would do: its diff, with the secrets hidden, and whether a person has to approve it. Changes nothing", "admin").with(s.containerFilePreview).io("AppEditInput", "AppEditPreview"),
		r("POST", "/containers/{id}/files/content", "Containers", "containerFileEdit", "Replaces a text in one of those files, has the app take it and checks it: if the app does not work, the file goes back as it was", "admin").acts().with(s.containerFileEdit).remediation().io("AppEditInput", "AppEdit"),
		r("POST", "/containers/{id}/{action}", "Containers", "containerAction", "Starts, stops or restarts a container (action: start, stop, restart)", "restart").acts().with(s.containerAction).remediation().io("", "ContainerActionResult"),
		r("GET", "/review", "Overview", "reviewList", "What Farranest added on its own and what waits for approval", "read").with(s.reviewList).io("", "[]ReviewItem"),
		r("POST", "/review/{id}/{verb}", "Overview", "reviewDecide", "Decides on a summary item (verb: ack, undo, approve, reject; approve and reject only with a person's session). Approving a command takes the sha256 and the seen of its card: without them, or with others, the answer is 409 not_now and nothing runs", "admin").with(s.reviewDecide).io("ReviewDecideInput", "Object"),
	}
}

func (s *Server) phase3Routes() []Route {
	return []Route{
		r("GET", "/approvals", "Approvals", "approvalsList", "Approvals of destructive actions requested by keys (status=)", "read").with(s.approvalsList).io("", "[]Approval"),
		r("GET", "/approvals/{id}", "Approvals", "approvalsGet", "An approval and, if it ran, its result", "read").with(s.approvalsGet).io("", "Approval"),
		// Public route: a session with admin, or the ntfy button's one-time token (?t=).
		r("POST", "/approvals/{id}/approve", "Approvals", "approvalsApprove", "Approves and runs (session with \"admin\", or ?t= from the ntfy button)").public(s.approvalDecide).io("", "Approval"),
		// Public route: the one-time token (?t=) of the ntfy button of an agent's proposal.
		r("POST", "/approvals/{id}/reject", "Approvals", "approvalsReject", "Rejects (session with \"admin\", or ?t= from the ntfy button)").public(s.approvalDecide).io("", "Approval"),
	}
}
