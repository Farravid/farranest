package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/runbooks"
)

// noTool are the operations no assistant has, and why. A new route goes here
// or gets its tool in internal/mcp.
var noTool = map[string][]string{
	"signs in, or is asked before anyone has":     {"healthz", "bootstrap", "openapi", "setupAdmin", "setupComplete", "login", "logout", "oidcStart", "oidcCallback"},
	"a program calls it, with its own credential": {"pushGet", "pushPost", "agentWS", "agentInstallSh", "agentDownload", "metrics", "mcpPost", "mcpGet", "mcpDelete"},
	"the person's own account and how they see the panel": {"accountPatch", "accountPassword", "totpBegin", "totpConfirm", "totpDisable", "sessionsList", "sessionRevoke",
		"overviewLayoutGet", "overviewLayoutPut", "overviewLayoutReset"},
	"gives access to Farranest: only a person does": {"usersList", "usersCreate", "usersDelete", "keysList", "keysCreate", "keysDelete",
		"machineApprove", "machineReject", "agentsEnroll", "mapToken", "mapPage"},
	"an approval is a person's yes, so no assistant gives it": {"approvalsApprove", "approvalsReject", "pilotActionApprove", "pilotActionReject", "reviewDecide"},
	"carries or decides where credentials go": {"providersPut", "aiConnsCreate", "aiConnsUpdate", "aiConnsDelete", "aiConnsTest", "proxmoxSettingsPut", "proxmoxTest",
		"reposCreate", "reposInit", "selfBackupDownload", "selfBackupStatus", "configFileExport"},
	"sets what Farranest does without asking, or whom it tells": {"settingsPut", "notificationsGet", "notificationsPut", "notificationsPreview", "notificationsReport", "notificationsTest",
		"networkSettingsPut", "updatesPolicy", "updatesSettingsPut", "pilotPut", "pilotRun", "pilotDigestSend", "statusPagePut"},
	"takes a file from the person's computer": {"kumaImportPreview", "kumaImport"},
	"the assistant's own conversations":       {"chatStatus", "chatServer", "chatList", "chatCreate", "chatDeleteAll", "chatGet", "chatRename", "chatDelete", "chatSend", "chatDecide"},
	"feeds the web with what a tool already gives": {"events", "containerLogStream", "containersGet", "monitorsHeartbeatsAll", "widgetDevices", "widgetMachines", "widgetUpdates",
		"mapGet", "mapSummary", "mcpTools"},
	"a drawing for people: the facts are in get_homelab_map": {"mapRegenerate"},
	"the weather": {"widgetWeather"},
	"there is nothing to do with it but wait for the next":          {"devicesDelete", "networkScan"},
	"forgets a backup repository":                                   {"reposDelete"},
	"turns a machine of Proxmox off, for people and their approval": {"proxmoxGuestPower"},
}

// pending are the ones that will have a tool (card 2A2). It only gets shorter.
var pending = []string{
	"proxmoxInventory", "thresholdsGet", "thresholdsPut", "machinesPatch", "settingsGet", "networkSettingsGet", "updatesSettingsGet", "providersList", "configFileGet",
	"statusPageGet", "outboundList", "newVersion", "scannerStatus", "updateRunsList", "updateRunsGet", "updateFixGet", "updateFixDiscard", "updatesSkip",
	"maintenanceList", "incidentAck", "incidentUnack", "incidentSilence", "devicesTimeline", "listRunbookRuns", "reviewList", "reposGet",
	"tasksVersion", "tasksRestore", "agentsActivity", "agentsVersion", "agentsRestore", "pilotDigest", "pilotUndo",
}

// Whatever a person can do in Farranest, an assistant can too, or it is written
// here why not.
func TestEveryOperationHasATool(t *testing.T) {
	why := map[string]string{}
	for reason, ops := range noTool {
		for _, op := range ops {
			if why[op] != "" {
				t.Errorf("%s has two reasons", op)
			}
			why[op] = reason
		}
	}
	for _, op := range pending {
		if why[op] != "" {
			t.Errorf("%s is pending and also has a reason not to have a tool", op)
		}
		why[op] = "pending"
	}
	used := toolRoutes(t)
	routes := allRoutes()
	for _, rt := range routes {
		has := slices.ContainsFunc(used, func(u string) bool { return fits(rt.Method+" "+rt.Path, u) })
		switch {
		case !has && why[rt.OperationID] == "":
			t.Errorf("%s (%s %s) has no tool: write it in internal/mcp, or its reason in noTool", rt.OperationID, rt.Method, rt.Path)
		case has && why[rt.OperationID] != "":
			t.Errorf("%s has a tool now: take it off the lists", rt.OperationID)
		}
		delete(why, rt.OperationID)
	}
	for op := range why {
		t.Errorf("%s is on a list and there is no such operation", op)
	}
	// And the other way round: a tool that calls no route is broken.
	for _, u := range used {
		if !slices.ContainsFunc(routes, func(rt httpapi.Route) bool { return fits(rt.Method+" "+rt.Path, u) }) {
			t.Errorf("a tool calls %s, which is no route", u)
		}
	}
}

// allRoutes are the routes of Farranest with every part of it turned on.
func allRoutes() []httpapi.Route {
	srv := &httpapi.Server{}
	// A family of routes is there when its part is: this turns on them all, the
	// ones to come too.
	v := reflect.ValueOf(srv).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.CanSet() && f.Kind() == reflect.Pointer && f.IsNil() {
			f.Set(reflect.New(f.Type().Elem()))
		}
	}
	out := srv.Routes()
	// What run() adds with AddRoutes.
	for _, r := range (&runbooks.Runner{}).Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, OperationID: r.OperationID})
	}
	for _, r := range (&homelab.Service{}).Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, OperationID: r.OperationID})
	}
	for _, r := range (&chat.Service{}).Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, OperationID: r.OperationID})
	}
	for _, m := range []string{"Post", "Get", "Delete"} {
		out = append(out, httpapi.Route{Method: strings.ToUpper(m), Path: "/api/v1/mcp", OperationID: "mcp" + m})
	}
	out = append(out, httpapi.Route{Method: "GET", Path: "/api/v1/mcp/tools", OperationID: "mcpTools"})
	return append(out, pilotRoutes(&pilot.Pilot{})...)
}

type recorder struct{ calls []string }

func (r *recorder) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	p, _, _ := strings.Cut(path, "?")
	r.calls = append(r.calls, method+" "+p)
	return 200, json.RawMessage(`{}`), nil
}

// toolRoutes calls every tool with each value of its options and gives back the
// requests they make.
func toolRoutes(t *testing.T) []string {
	rec := &recorder{}
	srv := &mcp.Server{Doer: rec}
	person := caller.Caller{Kind: "user", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	for _, d := range srv.Defs(person) {
		props := d.Schema["properties"].(map[string]any)
		full, enums := map[string]any{}, map[string][]string{}
		for name, v := range props {
			p := v.(map[string]any)
			switch p["type"] {
			case "string":
				full[name] = "x"
				if e, ok := p["enum"].([]string); ok {
					full[name], enums[name] = e[0], e
				}
			case "integer":
				full[name] = float64(10)
			case "boolean":
				full[name] = true
			case "array":
				full[name] = []any{float64(1)}
			}
		}
		calls := []map[string]any{full}
		for name, values := range enums {
			for _, v := range values {
				a := maps.Clone(full)
				a[name] = v
				calls = append(calls, a)
			}
		}
		for _, a := range calls {
			if _, err := srv.Invoke(context.Background(), person, d.Name, a); err != nil {
				t.Fatalf("%s %v: %v", d.Name, a, err)
			}
		}
	}
	return rec.calls
}

// fits: the request is one of this route ("GET /monitors/{id}").
func fits(route, request string) bool {
	a, b := strings.Split(route, "/"), strings.Split(request, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if v, err := url.PathUnescape(b[i]); a[i] != b[i] && (err != nil || v == "" || !strings.HasPrefix(a[i], "{")) {
			return false
		}
	}
	return true
}
