package httpapi

import (
	"net/http"

	"github.com/farravid/farranest/internal/caller"
)

// Route is one API operation. The mux, the OpenAPI document and the tests are
// built from the same list, so a route can't be served without being
// documented (ARCHITECTURE.md, «Una sola puerta: la API»).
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
	if s.Fleet != nil {
		rs = append(rs, s.fleetRoutes()...)
		rs = append(rs, s.backupRoutes()...)
		rs = append(rs, s.taskRoutes()...)
		rs = append(rs, s.repoRoutes()...)
	}
	rs = append(rs, s.phase3Routes()...)
	rs = append(rs, s.aiConnRoutes()...)
	if s.Network != nil {
		rs = append(rs, s.networkRoutes()...)
	}
	if s.Updates != nil {
		rs = append(rs, s.updatesRoutes()...)
	}
	if s.Agents != nil {
		rs = append(rs, s.agentRoutes()...)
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
func (rt Route) acts() Route            { rt.Acts = true; return rt }
func (rt Route) stream(ct string) Route { rt.Stream, rt.ContentType = true, ct; return rt }

func (s *Server) coreRoutes() []Route {
	return []Route{
		r("GET", "/healthz", "Sistema", "healthz", "Comprueba que Farranest y su base de datos responden").public(s.healthz).io("", "Object"),
		r("GET", "/bootstrap", "Sistema", "bootstrap", "Estado inicial para la web: asistente, sesión, CSRF, modo demo").public(s.bootstrap).io("", "Bootstrap"),
		r("GET", "/openapi.json", "Sistema", "openapi", "Esta especificación OpenAPI 3.1").public(s.openapi).io("", "Object"),
		r("POST", "/setup/admin", "Acceso", "setupAdmin", "Crea la cuenta de administración (solo la primera vez)").public(s.setupAdmin).io("SetupAdmin", "Login"),
		r("POST", "/setup/complete", "Acceso", "setupComplete", "Marca el asistente de primer arranque como terminado", "admin").with(s.setupComplete).io("", "Object"),
		r("POST", "/auth/login", "Acceso", "login", "Inicia sesión con usuario, contraseña y TOTP").public(s.login).io("LoginRequest", "Login"),
		r("POST", "/auth/logout", "Acceso", "logout", "Cierra la sesión actual").person().with(s.logout).io("", "Object"),
		r("GET", "/auth/oidc/start", "Acceso", "oidcStart", "Empieza el inicio de sesión con OIDC (redirección)").public(s.oidcStart).stream("text/html"),
		r("GET", "/auth/oidc/callback", "Acceso", "oidcCallback", "Vuelta del proveedor OIDC (redirección)").public(s.oidcCallback).stream("text/html"),

		r("PATCH", "/account", "Cuenta", "accountPatch", "Cambia idioma y tema de tu cuenta").person().with(s.accountPatch).io("AccountPatch", "User"),
		r("POST", "/account/password", "Cuenta", "accountPassword", "Cambia tu contraseña y cierra tus otras sesiones").person().with(s.accountPassword).io("PasswordChange", "Object"),
		r("POST", "/account/totp/begin", "Cuenta", "totpBegin", "Empieza a activar la verificación en dos pasos").person().with(s.totpBegin).io("", "TOTPBegin"),
		r("POST", "/account/totp/confirm", "Cuenta", "totpConfirm", "Confirma la verificación en dos pasos con un código").person().with(s.totpConfirm).io("TOTPCode", "User"),
		r("POST", "/account/totp/disable", "Cuenta", "totpDisable", "Desactiva la verificación en dos pasos").person().with(s.totpDisable).io("PasswordOnly", "User"),
		r("GET", "/account/sessions", "Cuenta", "sessionsList", "Lista tus sesiones abiertas").person().with(s.sessionsList).io("", "[]Session"),
		r("DELETE", "/account/sessions/{id}", "Cuenta", "sessionRevoke", "Cierra una de tus sesiones").person().with(s.sessionRevoke).io("", "Object"),
		r("GET", "/account/overview", "Cuenta", "overviewLayoutGet", "Qué secciones de Overview ves y en qué orden").person().with(s.overviewLayoutGet).io("", "OverviewLayout"),
		r("PUT", "/account/overview", "Cuenta", "overviewLayoutPut", "Guarda qué secciones de Overview ves y en qué orden; las que falten se añaden al final").person().with(s.overviewLayoutPut).io("OverviewLayoutInput", "OverviewLayout"),
		r("DELETE", "/account/overview", "Cuenta", "overviewLayoutReset", "Vuelve a las secciones de Overview por defecto").person().with(s.overviewLayoutReset).io("", "OverviewLayout"),

		r("GET", "/users", "Usuarios", "usersList", "Lista los usuarios", "admin").with(s.usersList).io("", "[]User"),
		r("POST", "/users", "Usuarios", "usersCreate", "Crea un usuario con sus permisos", "admin").person().with(s.usersCreate).io("UserCreate", "User"),
		r("DELETE", "/users/{id}", "Usuarios", "usersDelete", "Borra un usuario", "admin").person().with(s.usersDelete).io("", "Object"),

		r("GET", "/apikeys", "Claves", "keysList", "Lista las claves de API", "admin").with(s.keysList).io("", "[]ApiKey"),
		r("POST", "/apikeys", "Claves", "keysCreate", "Crea una clave de API; el token se muestra una sola vez", "admin").person().with(s.keysCreate).io("ApiKeyCreate", "ApiKeyCreated"),
		r("DELETE", "/apikeys/{id}", "Claves", "keysDelete", "Revoca una clave de API", "admin").person().with(s.keysDelete).io("", "Object"),

		r("GET", "/services", "Servicios", "servicesList", "Lista los servicios de Inicio con su estado", "read").with(s.servicesList).io("", "[]Service"),
		r("POST", "/services", "Servicios", "servicesCreate", "Añade un servicio a mano", "admin").with(s.servicesCreate).io("ServiceInput", "Service"),
		r("PATCH", "/services/{id}", "Servicios", "servicesPatch", "Edita un servicio", "admin").with(s.servicesPatch).io("ServiceInput", "Service"),
		r("POST", "/services/{id}/archive", "Servicios", "servicesArchive", "Archiva un servicio y sus comprobaciones: sale de Inicio, no se borra nada", "admin").with(s.servicesArchive).io("", "Service"),
		r("POST", "/services/{id}/unarchive", "Servicios", "servicesUnarchive", "Desarchiva un servicio y las comprobaciones que se archivaron con él", "admin").with(s.servicesUnarchive).io("", "Service"),
		r("DELETE", "/services/{id}", "Servicios", "servicesDelete", "Quita un servicio de Inicio (con una clave, espera aprobación)", "destructive").with(s.servicesDelete).destructive().io("", "Object"),
		r("GET", "/discovered", "Descubrimiento", "discoveredList", "Servicios detectados aún pendientes", "read").with(s.discoveredList).io("", "[]Discovered"),
		r("POST", "/discovered/{id}/accept", "Descubrimiento", "discoveredAccept", "Incorpora un servicio detectado", "admin").with(s.discoveredAccept).io("Object", "Object"),
		r("POST", "/discovered/{id}/dismiss", "Descubrimiento", "discoveredDismiss", "Descarta un servicio detectado para siempre", "admin").with(s.discoveredDismiss).io("", "Object"),
		r("POST", "/discovery/scan", "Descubrimiento", "discoveryScan", "Busca servicios nuevos ahora", "admin").with(s.discoveryScan).io("", "Object"),
		r("GET", "/discovery/providers", "Descubrimiento", "providersList", "Fuentes de descubrimiento y su estado", "read").with(s.providersList).io("", "[]DiscoveryProvider"),
		r("PUT", "/discovery/providers/{kind}", "Descubrimiento", "providersPut", "Activa o configura una fuente de descubrimiento", "admin").person().with(s.providersPut).io("DiscoveryProviderInput", "DiscoveryProvider"),

		r("GET", "/monitors", "Monitores", "monitorsList", "Lista los monitores con su estado", "read").with(s.monitorsList).io("", "[]Monitor"),
		r("POST", "/monitors", "Monitores", "monitorsCreate", "Crea un monitor", "admin").with(s.monitorsCreate).io("MonitorInput", "Monitor"),
		r("GET", "/monitors/{id}", "Monitores", "monitorsGet", "Un monitor", "read").with(s.monitorsGet).io("", "Monitor"),
		r("PATCH", "/monitors/{id}", "Monitores", "monitorsPatch", "Edita un monitor", "admin").with(s.monitorsPatch).io("MonitorInput", "Monitor"),
		r("DELETE", "/monitors/{id}", "Monitores", "monitorsDelete", "Borra un monitor y su historial (con una clave, espera aprobación)", "destructive").with(s.monitorsDelete).destructive().io("", "Object"),
		r("POST", "/monitors/{id}/pause", "Monitores", "monitorsPause", "Pausa o reanuda un monitor", "admin").with(s.monitorsPause).io("PauseInput", "Monitor"),
		r("POST", "/monitors/{id}/archive", "Monitores", "monitorsArchive", "Archiva una comprobación: deja de comprobarse y de avisar, se conserva su historial", "admin").with(s.monitorsArchive).io("", "Monitor"),
		r("POST", "/monitors/{id}/unarchive", "Monitores", "monitorsUnarchive", "Desarchiva una comprobación", "admin").with(s.monitorsUnarchive).io("", "Monitor"),
		r("POST", "/monitors/{id}/check", "Monitores", "monitorsCheck", "Comprueba un monitor ahora", "read").with(s.monitorsCheck).io("", "Heartbeat"),
		r("GET", "/monitors/{id}/history", "Monitores", "monitorsHistory", "Historial de latencia y estado (24h, 7d, 30d, 1y)", "read").with(s.monitorsHistory).io("", "History"),
		r("GET", "/monitors/{id}/heartbeats", "Monitores", "monitorsHeartbeats", "Últimas comprobaciones", "read").with(s.monitorsHeartbeats).io("", "[]Heartbeat"),
		r("GET", "/uptime/summary", "Monitores", "uptimeSummary", "Resumen de estados", "read").with(s.uptimeSummary).io("", "UptimeSummary"),
		r("GET", "/push/{token}", "Monitores", "pushGet", "Señal de un monitor push (sin sesión: el token es la credencial)").public(s.push).io("", "Object"),
		r("POST", "/push/{token}", "Monitores", "pushPost", "Señal de un monitor push (sin sesión: el token es la credencial)").public(s.push).io("", "Object"),

		r("GET", "/incidents", "Incidencias", "incidentsList", "Lista las incidencias", "read").with(s.incidentsList).io("", "[]Incident"),
		r("GET", "/incidents/{id}", "Incidencias", "incidentGet", "Una incidencia con contexto: monitor, servicio, comprobaciones, logs (con «logs») e intentos de arreglo", "read").with(s.incidentGet).io("", "IncidentDetail"),

		r("GET", "/maintenance", "Mantenimiento", "maintenanceList", "Ventanas de mantenimiento", "read").with(s.maintenanceList).io("", "[]Maintenance"),
		r("POST", "/maintenance", "Mantenimiento", "maintenanceCreate", "Abre o programa una ventana de mantenimiento", "restart", "admin").with(s.maintenanceCreate).remediation().io("MaintenanceInput", "Maintenance"),
		r("DELETE", "/maintenance/{id}", "Mantenimiento", "maintenanceDelete", "Cierra o cancela una ventana de mantenimiento", "restart", "admin").with(s.maintenanceDelete).io("", "Object"),

		r("GET", "/settings", "Ajustes", "settingsGet", "Ajustes (sin secretos)", "read").with(s.settingsGet).io("", "Settings"),
		r("PUT", "/settings/{section}", "Ajustes", "settingsPut", "Cambia una sección de ajustes", "admin").person().with(s.settingsPut).io("Object", "Settings"),
		r("GET", "/settings/notifications", "Ajustes", "notificationsGet", "Configuración de avisos (sin secretos; el tema de ntfy recibe los botones de aprobar, así que solo «admin»)", "admin").with(s.notificationsGet).io("", "NotificationSettings"),
		r("PUT", "/settings/notifications", "Ajustes", "notificationsPut", "Cambia la configuración de avisos", "admin").person().with(s.notificationsPut).io("NotificationSettings", "NotificationSettings"),
		r("POST", "/settings/notifications/test", "Ajustes", "notificationsTest", "Envía un aviso de prueba", "admin").with(s.notificationsTest).io("Object", "Object"),
		r("GET", "/outbound", "Ajustes", "outboundList", "Cada destino al que Farranest se conecta y por qué", "read").with(s.outboundList).io("", "[]Outbound"),

		r("GET", "/widgets/weather", "Widgets", "widgetWeather", "El tiempo", "read").with(s.widgetWeather).io("", "Object"),
		r("GET", "/widgets/machines", "Widgets", "widgetMachines", "Resumen de máquinas para Inicio", "read").with(s.widgetMachines).io("", "Object"),

		r("GET", "/containers/{id}/logs", "Contenedores", "containerLogs", "Últimas líneas de log de un contenedor (datos no confiables)", "logs").with(s.containerLogs).io("", "LogLines"),

		r("GET", "/audit", "Auditoría", "auditList", "Registro de auditoría", "read").with(s.auditList).io("", "[]AuditEntry"),
		r("POST", "/audit/{id}/undo", "Auditoría", "auditUndo", "Deshace una acción de la auditoría", "admin").person().with(s.auditUndo).io("", "Object"),

		r("GET", "/events", "Eventos", "events", "Eventos en vivo (SSE): monitor, heartbeat, incident, machine, container, review, approval…", "read").with(s.events).stream("text/event-stream"),
	}
}

func (s *Server) fleetRoutes() []Route {
	return []Route{
		r("GET", "/machines", "Máquinas", "machinesList", "Lista las máquinas", "read").with(s.machinesList).io("", "[]Machine"),
		r("GET", "/machines/{id}", "Máquinas", "machinesGet", "Una máquina", "read").with(s.machinesGet).io("", "Machine"),
		r("PATCH", "/machines/{id}", "Máquinas", "machinesPatch", "Cambia nombre o «encendido» de una máquina", "admin").with(s.machinesPatch).io("MachinePatch", "Machine"),
		r("GET", "/machines/{id}/metrics", "Máquinas", "machinesMetrics", "Series de métricas (range, metrics)", "read").with(s.machinesMetrics).io("", "MetricSeries"),
		r("GET", "/machines/{id}/smart", "Máquinas", "machinesSmart", "Salud de los discos (SMART) con su historial (range=24h|7d|30d|1y)", "read").with(s.machinesSmart).io("", "SmartView"),
		r("GET", "/machines/{id}/thresholds", "Máquinas", "thresholdsGet", "Umbrales de una máquina", "read").with(s.thresholdsGet).io("", "[]Threshold"),
		r("PUT", "/machines/{id}/thresholds", "Máquinas", "thresholdsPut", "Sustituye los umbrales de una máquina", "admin").with(s.thresholdsPut).io("[]Threshold", "[]Threshold"),
		r("GET", "/machines/{id}/units", "Máquinas", "unitsList", "Unidades de systemd vigiladas", "read").with(s.unitsList).io("", "[]Unit"),
		r("GET", "/machines/{id}/units/{unit}/logs", "Máquinas", "unitLogs", "Journal de una unidad (datos no confiables)", "logs").with(s.unitLogs).io("", "LogLines"),
		r("POST", "/machines/{id}/units/{unit}/restart", "Máquinas", "unitRestart", "Reinicia una unidad de la lista cerrada del agente", "restart").acts().with(s.unitRestart).remediation().io("", "Object"),
		r("POST", "/machines/{id}/approve", "Máquinas", "machineApprove", "Confía en una máquina pendiente", "admin").person().with(s.machineApprove).io("", "Object"),
		r("POST", "/machines/{id}/reject", "Máquinas", "machineReject", "Rechaza una máquina pendiente", "admin").person().with(s.machineReject).io("", "Object"),
		r("POST", "/machines/{id}/docker/prune", "Máquinas", "dockerPrune", "Poda imágenes sin uso o la caché de build del host de Farranest (con una clave, espera aprobación)", "destructive").acts().with(s.dockerPrune).destructive().io("PruneInput", "PruneResult"),
		r("POST", "/agents/enroll", "Agentes", "agentsEnroll", "Crea un token de alta y los comandos de instalación", "admin").person().with(s.agentsEnroll).io("", "Enrollment"),
		r("GET", "/agent/ws", "Agentes", "agentWS", "Canal cifrado del agente (WebSocket; el saludo decide quién es)").public(s.Fleet.ServeWS).stream("application/octet-stream"),
		r("GET", "/agent/install.sh", "Agentes", "agentInstallSh", "Script de instalación del agente para Linux").public(s.agentScript).stream("text/plain"),
		r("GET", "/agent/download/{platform}", "Agentes", "agentDownload", "Binario del agente (linux-amd64, linux-arm64)").public(s.agentDownload).stream("application/octet-stream"),
		r("GET", "/containers", "Contenedores", "containersList", "Lista los contenedores (machine= para filtrar)", "read").with(s.containersList).io("", "[]Container"),
		r("GET", "/containers/{id}", "Contenedores", "containersGet", "Un contenedor", "read").with(s.containersGet).io("", "Container"),
		r("GET", "/containers/{id}/logs/stream", "Contenedores", "containerLogStream", "Logs en vivo (SSE, datos no confiables)", "logs").with(s.containerLogStream).stream("text/event-stream"),
		r("POST", "/containers/{id}/{action}", "Contenedores", "containerAction", "Arranca, para o reinicia un contenedor (action: start, stop, restart)", "restart").acts().with(s.containerAction).remediation().io("", "ContainerActionResult"),
		r("GET", "/review", "Resumen", "reviewList", "Lo que Farranest añadió solo y lo que espera aprobación", "read").with(s.reviewList).io("", "[]ReviewItem"),
		r("POST", "/review/{id}/{verb}", "Resumen", "reviewDecide", "Decide sobre un elemento del resumen (verb: ack, undo, approve, reject; aprobar y rechazar solo con la sesión de una persona)", "admin").with(s.reviewDecide).io("", "Object"),
	}
}

func (s *Server) phase3Routes() []Route {
	return []Route{
		r("GET", "/approvals", "Aprobaciones", "approvalsList", "Aprobaciones de acciones destructivas pedidas por claves (status=)", "read").with(s.approvalsList).io("", "[]Approval"),
		r("GET", "/approvals/{id}", "Aprobaciones", "approvalsGet", "Una aprobación y, si se ejecutó, su resultado", "read").with(s.approvalsGet).io("", "Approval"),
		// Public route: a session with admin, or the ntfy button's one-time token (?t=).
		r("POST", "/approvals/{id}/approve", "Aprobaciones", "approvalsApprove", "Aprueba y ejecuta (sesión con «admin», o ?t= del botón de ntfy)").public(s.approvalDecide).io("", "Approval"),
		// Public route: the one-time token (?t=) of the ntfy button of an agent's proposal.
		r("POST", "/approvals/pilot/{id}/approve", "Piloto", "pilotActionApprove", "Aprueba la acción que propuso un agente (?t= del botón de ntfy)").public(s.pilotButton).io("", "Object"),
		r("POST", "/approvals/pilot/{id}/reject", "Piloto", "pilotActionReject", "Rechaza la acción que propuso un agente (?t= del botón de ntfy)").public(s.pilotButton).io("", "Object"),
		r("POST", "/approvals/{id}/reject", "Aprobaciones", "approvalsReject", "Rechaza (sesión con «admin», o ?t= del botón de ntfy)").public(s.approvalDecide).io("", "Approval"),
	}
}
