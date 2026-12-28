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
	"a program calls it, with its own credential": {"pushGet", "pushPost", "agentWS", "agentInstallSh", "agentInstallPs1", "agentDownload", "metrics", "mcpPost", "mcpGet", "mcpDelete"},
	"the person's own account and how they see the panel": {"accountPatch", "accountPassword", "totpBegin", "totpConfirm", "totpDisable", "sessionsList", "sessionRevoke",
		"overviewLayoutGet", "overviewLayoutPut", "overviewLayoutReset"},
	"gives access to Farranest: only a person does": {"usersList", "usersCreate", "usersDelete", "keysList", "keysCreate", "keysDelete",
		"machineApprove", "machineReject", "agentsEnroll", "mapToken", "mapPage"},
	"an approval is a person's yes, so no assistant gives it": {"approvalsApprove", "approvalsReject", "reviewDecide"},
	"carries or decides where credentials go": {"providersPut", "aiConnsCreate", "aiConnsUpdate", "aiConnsDelete", "aiConnsTest", "outsideList", "outsideCreate", "outsideUpdate", "outsideDelete", "outsideTest", "outsideTool", "proxmoxSettingsPut", "proxmoxTest",
		"reposCreate", "reposInit", "selfBackupDownload"},
	"sets what Farranest does without asking, or whom it tells": {"settingsPut", "notificationsGet", "notificationsPut", "notificationsPreview", "notificationsTest",
		"networkSettingsPut", "updatesPolicy", "updatesSettingsPut", "pilotPut", "pilotRun", "pilotDigestSend", "statusPagePut", "notificationsReport"},
	"a picture on a card, for a person to look at and choose":                                                {"servicesImage", "servicesImageSet", "servicesImageDelete"},
	"writes what the assistants are told: only a person does":                                                {"skillsCreate", "skillsUpdate", "skillsDelete", "skillsEnable", "notesCreate", "notesUpdate", "notesAccept", "notesDelete", "learnedSkillDecide"},
	"shows a change before making it: edit_app_config asks it by itself, and gives what it says in its card": {"containerFilePreview"},
	"shows a command before a person approves it: run_command asks it by itself":                             {"machineCommandPreview"},
	"shows a proposed command to the person who decides on it":                                               {"pilotCommand"},
	"stops a command a person approved: only a person does":                                                  {"machineCommandStop"},
	"a file for the person to keep: list_monitors and get_monitor give what it holds":                        {"configFileExport"},
	"takes a file from the person's computer":                                                                {"kumaImportPreview", "kumaImport"},
	"the assistant's own conversations":                                                                      {"chatStatus", "chatServer", "chatList", "chatCreate", "chatDeleteAll", "chatGet", "chatRename", "chatDelete", "chatSend", "chatDecide", "chatStop", "chatContinue", "chatSeen"},
	"feeds the web with what a tool already gives": {"events", "containerLogStream", "containersGet", "monitorsHeartbeatsAll", "widgetDevices", "widgetMachines", "widgetUpdates",
		"mapGet", "mapSummary", "mcpTools", "skillsList", "notesList", "notesBrief", "learnedSkills"},
	"a drawing for people: the facts are in get_homelab_map": {"mapRegenerate"},
	"what a person already knows is theirs to say":           {"houseReviewKnow", "houseReviewUnknow"},
	"the weather": {"widgetWeather"},
	"marks what no assistant changes without asking: only a person does":        {"handsOffList", "handsOffSet", "handsOffRemove"},
	"deletes the history of a device; mark_device_known is what puts one right": {"devicesDelete"},
	"forgets a backup repository":                                               {"reposDelete"},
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
	used := toolRoutes(t)
	routes := allRoutes()
	has := map[string]bool{}
	for tool, requests := range used {
		for _, u := range requests {
			rt := routeOf(routes, u)
			if rt == nil { // a tool that calls no route is broken
				t.Errorf("%s calls %s, which is no route", tool, u)
				continue
			}
			has[rt.OperationID] = true
		}
	}
	for _, rt := range routes {
		has := has[rt.OperationID]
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
}

// The literal route answers, as in the server's own router.
func TestRequestGoesToTheLiteralRoute(t *testing.T) {
	routes := []httpapi.Route{{Method: "POST", Path: "/ignored/{id}", OperationID: "one"}, {Method: "POST", Path: "/ignored/stop", OperationID: "stop"}}
	for request, want := range map[string]string{"POST /ignored/stop": "stop", "POST /ignored/7": "one"} {
		if rt := routeOf(routes, request); rt == nil || rt.OperationID != want {
			t.Errorf("%s: %+v, want %s", request, rt, want)
		}
	}
	if rt := routeOf(routes, "GET /ignored/7"); rt != nil {
		t.Errorf("no such route: %+v", rt)
	}
}

// What a tool returns is outside text or not whichever tool returns it: one that
// changes a monitor gives back the same monitor as the one that reads it.
func TestToolsMarkTheSameDataAlike(t *testing.T) {
	marked := map[string]string{} // response type → a tool that marks it
	of := map[string][]string{}
	routes := allRoutes()
	outside := map[string]bool{}
	for _, tl := range mcp.Tools {
		outside[tl.Name] = len(tl.Untrusted) > 0
	}
	for tool, requests := range toolRoutes(t) {
		for _, u := range requests {
			rt := routeOf(routes, u)
			if rt == nil || rt.Response == "" || rt.Response == "Object" {
				continue
			}
			typ := strings.TrimPrefix(rt.Response, "[]")
			of[typ] = append(of[typ], tool)
			if outside[tool] {
				marked[typ] = tool
			}
		}
	}
	for typ, tools := range of {
		slices.Sort(tools)
		for _, tool := range slices.Compact(tools) {
			if marked[typ] != "" && !outside[tool] {
				t.Errorf("%s returns a %s without Untrusted, and %s marks it", tool, typ, marked[typ])
			}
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
	return append(srv.Routes(), partRoutes(&runbooks.Runner{}, &mcp.Server{}, &chat.Service{}, &homelab.Service{}, &pilot.Pilot{})...)
}

type recorder struct {
	calls []string
	body  any // of the last one
}

func (r *recorder) Do(_ context.Context, _ caller.Caller, method, path string, body any, _ map[string]string) (int, json.RawMessage, error) {
	r.body = body
	p, _, _ := strings.Cut(path, "?")
	r.calls = append(r.calls, method+" "+p)
	if strings.HasSuffix(p, "/command/preview") { // without it, run_command asks nothing
		return 200, json.RawMessage(`{"shown":"x","sha256":"x","seen":"x"}`), nil
	}
	return 200, json.RawMessage(`{}`), nil
}

// toolRoutes calls every tool with each value of its options and gives back the
// requests each one makes.
func toolRoutes(t *testing.T) map[string][]string {
	out := map[string][]string{}
	for tool, calls := range toolCalls(t) {
		for _, c := range calls {
			out[tool] = append(out[tool], c.request)
		}
	}
	return out
}

type toolCall struct {
	args    map[string]any
	request string // "METHOD path"
	body    []byte
}

func toolCalls(t *testing.T) map[string][]toolCall {
	out := map[string][]toolCall{}
	person := caller.Caller{Kind: "user", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	for _, d := range (&mcp.Server{}).Defs(person) {
		rec := &recorder{}
		srv := &mcp.Server{Doer: rec}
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
		if _, ok := full["dryRun"]; ok {
			a := maps.Clone(full)
			delete(a, "dryRun")
			calls = append(calls, a)
		}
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
			// Its own request is the last one: it may have read something before.
			body, _ := json.Marshal(rec.body)
			out[d.Name] = append(out[d.Name], toolCall{a, rec.calls[len(rec.calls)-1], body})
		}
	}
	return out
}

// routeOf is the route that answers a request; nil when none does.
func routeOf(routes []httpapi.Route, request string) *httpapi.Route {
	var found *httpapi.Route
	for i, rt := range routes {
		if route := rt.Method + " " + rt.Path; route == request {
			return &routes[i]
		} else if found == nil && fits(route, request) {
			found = &routes[i]
		}
	}
	return found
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
