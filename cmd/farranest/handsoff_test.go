package main

import (
	"context"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/store"
)

// Every operation that changes something says what it touches in
// internal/handsoff, or is here as one that touches nothing a person can mark.
func TestEveryChangeIsHeldByTheMark(t *testing.T) {
	param := regexp.MustCompile(`\{[^}]*\}`)
	free := map[string]bool{}
	for _, rt := range allRoutes() {
		keys, known := handsoff.Touches(rt.Method, param.ReplaceAllString(rt.Path, "1"), []byte(`{"serviceId":1,"monitorId":1,"machineId":1,"target":"x"}`))
		switch {
		case !known:
			t.Errorf("%s (%s %s): say what it touches in internal/handsoff/touches.go", rt.OperationID, rt.Method, rt.Path)
		case rt.Method != "GET" && len(keys) == 0:
			free[rt.OperationID] = true
			if !touchesNothing[rt.OperationID] {
				t.Errorf("%s (%s %s) touches nothing that can be marked: add it to touchesNothing if that is right", rt.OperationID, rt.Method, rt.Path)
			}
		}
	}
	for op := range touchesNothing {
		if !free[op] {
			t.Errorf("%s is in touchesNothing and it is not so", op)
		}
	}
}

// Every tool that changes something asks when what it changes is marked.
func TestEveryToolAsksForTheMark(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Close() // with marks that can't be read, everything that can be marked is
	srv := &mcp.Server{Doer: &recorder{}, HandsOff: &handsoff.Marks{DB: st.DB}}
	person := caller.Caller{Kind: "user", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	held := 0
	for tool, calls := range toolCalls(t) {
		for _, c := range calls {
			// The other test answers for what touches nothing.
			method, path, _ := strings.Cut(c.request, " ")
			if keys, _ := handsoff.Touches(method, path, c.body); len(keys) == 0 {
				continue
			}
			held++
			v := srv.Judge(context.Background(), person, tool, c.args, mcp.Case{})
			if v.Class != mcp.Ask || !strings.Contains(v.Says, "hands off") {
				t.Errorf("%s %v (%s) skips the mark: %+v", tool, c.args, c.request, v)
			}
		}
	}
	if held < 40 {
		t.Fatalf("only %d calls change something that can be marked", held)
	}
}

// everythingIsOne is a homelab where everything has the id 1 and hangs from the
// machine 1, its container "web", its service and its monitor. The machine 2 is
// apart from all that.
func everythingIsOne(t *testing.T) *handsoff.Marks {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, q := range []string{
		`INSERT INTO monitors(id,config,created_at) VALUES(1,'{"name":"Web","type":"http","serviceId":1,"machineId":1}',0)`,
		`INSERT INTO machines(id,name,local,monitor_id,status_since,created_at) VALUES(1,'nas',1,1,0,0),(2,'apart',0,NULL,0,0)`,
		`INSERT INTO services(id,name,source,source_ref,monitor_id,created_at) VALUES(1,'Web','docker','web',1,0)`,
		`INSERT INTO tasks(id,machine_id,name,def,version,updated_by,updated_at) VALUES(1,1,'clean','{}',1,'sam',0)`,
		`INSERT INTO jobs(id,machine_id,job_id,data,seen_at) VALUES(1,1,'nightly','{}',0)`,
		`INSERT INTO backup_repos(id,machine_id,name,url,password_file,created_by,created_at) VALUES(1,1,'main','/srv/repo','/etc/pw','sam',0)`,
		`INSERT INTO incidents(id,monitor_id,started_at,status,cause) VALUES(1,1,0,'down','')`,
		`INSERT INTO maintenance(id,name,monitor_ids,starts_at,ends_at,created_at) VALUES(1,'w','[1]',0,1,0)`,
		`INSERT INTO update_runs(id,container_id,state,started_at,data) VALUES(1,'1:web','done',0,'{}')`,
		`INSERT INTO update_fixes(id,run_id,container_id,state,created_at,data) VALUES(1,1,'1:web','open',0,'{}')`,
		`INSERT INTO pilot_actions(id,action,target,title,mode,state,created_at) VALUES(1,'updates.patch','update:1:web','Update web','ask','awaiting',0)`,
		`INSERT INTO proxmox_links(machine_id,parents,guest) VALUES(1,'[]','qemu/1')`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return &handsoff.Marks{DB: st.DB, Containers: func() []handsoff.Container {
		return []handsoff.Container{{ID: "1:web", MachineID: 1, Name: "web", Local: true, ServiceID: 1, MonitorID: 1}, {ID: "2:web", MachineID: 2, Name: "web"}}
	}}
}

// The spellings of 1 and of 1:web a route takes; the first is the one the marks have.
var (
	numbers    = []string{"1", "01", "+1", "%31"}
	containers = []string{"1:web", "web", "01:web", "+1:web", "0:web", "+0:web", "1%3Aweb", "%77eb"}
)

// A mark holds a change however the request writes the id.
func TestTheMarkKnowsEverySpelling(t *testing.T) {
	ctx := context.Background()
	param := regexp.MustCompile(`\{[^}]*\}`)
	for _, mark := range [][2]string{{"service", "1"}, {"container", "1:web"}, {"machine", "1"}, {"monitor", "1"}, {"machine", "2"}} {
		m := everythingIsOne(t)
		if err := m.Set(ctx, mark[0], mark[1], "sam"); err != nil {
			t.Fatal(err)
		}
		held := func(rt httpapi.Route, id string) bool {
			path := param.ReplaceAllString(strings.Replace(rt.Path, "{kind}", "qemu", 1), id)
			keys, _ := handsoff.Touches(rt.Method, path, []byte(`{"machineId":1,"monitorIds":[1],"target":"web"}`))
			return m.Touched(ctx, keys) != nil
		}
		n := 0
		for _, rt := range allRoutes() {
			if rt.Method == "GET" || touchesNothing[rt.OperationID] || !strings.Contains(rt.Path, "{") {
				continue
			}
			ids, wrong := numbers, []string{"x", "0", "-1", "1.0"}
			if strings.HasPrefix(rt.Path, "/api/v1/containers/{") || strings.HasPrefix(rt.Path, "/api/v1/updates/{") {
				ids, wrong = containers, []string{"3f1c9ab0de12", "7:web", "1:"}
			}
			want := held(rt, ids[0])
			if want {
				n++
			}
			for _, id := range ids[1:] {
				if held(rt, id) != want {
					t.Errorf("%s:%s marked: %s is held with %s (%v) and not the same with %s", mark[0], mark[1], rt.OperationID, ids[0], want, id)
				}
			}
			for _, id := range wrong {
				if !held(rt, id) {
					t.Errorf("%s:%s marked: %s goes on with %s, which nobody can tell what it is", mark[0], mark[1], rt.OperationID, id)
				}
			}
		}
		if mark[1] == "2" == (n > 10) {
			t.Errorf("%s:%s marked holds %d operations", mark[0], mark[1], n)
		}
	}
}

// The same over MCP, where a container is an argument.
func TestTheMarkKnowsEverySpellingOverMCP(t *testing.T) {
	ctx := context.Background()
	m := everythingIsOne(t)
	if err := m.Set(ctx, "container", "1:web", "sam"); err != nil {
		t.Fatal(err)
	}
	srv := &mcp.Server{Doer: &recorder{}, HandsOff: m}
	person := caller.Caller{Kind: "user", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	asks := func(tool string, args map[string]any) {
		t.Helper()
		if v := srv.Judge(ctx, person, tool, args, mcp.Case{}); v.Class != mcp.Ask || !strings.Contains(v.Says, "hands off") {
			t.Errorf("%s %v skips the mark: %+v", tool, args, v)
		}
	}
	tools := 0
	for tool, calls := range toolCalls(t) {
		for _, c := range calls {
			if _, ok := c.args["container"]; !ok || strings.HasPrefix(c.request, "GET ") {
				continue
			}
			tools++
			for _, id := range containers[:6] {
				args := maps.Clone(c.args)
				args["container"] = id
				asks(tool, args)
			}
		}
	}
	if tools < 5 {
		t.Fatalf("only %d calls change a container", tools)
	}
	for _, target := range []string{"1:web", "web", "Web", " web", "WEB ", " 1:web"} {
		asks("run_runbook", map[string]any{"runbookId": "restart", "target": target})
	}
}

func set(groups ...string) map[string]bool {
	out := map[string]bool{}
	for _, op := range strings.Fields(strings.Join(groups, " ")) {
		out[op] = true
	}
	return out
}

var touchesNothing = set(
	// People, sessions and Farranest's own settings.
	"setupAdmin setupComplete login logout accountPatch accountPassword totpBegin totpConfirm totpDisable sessionRevoke",
	"overviewLayoutPut overviewLayoutReset usersCreate usersDelete keysCreate keysDelete settingsPut notificationsPut",
	"notificationsPreview notificationsTest networkSettingsPut updatesSettingsPut proxmoxSettingsPut proxmoxTest statusPagePut",
	"providersPut mapRegenerate mapToken kumaImportPreview handsOffSet handsOffRemove",
	// The assistants themselves, their skills and the chat.
	"aiConnsCreate aiConnsUpdate aiConnsDelete aiConnsTest outsideCreate outsideUpdate outsideDelete outsideTest outsideTool skillsCreate skillsUpdate skillsDelete skillsEnable agentsUpdate",
	"agentsRestore pilotPut pilotRun pilotDigestSend mcpPost mcpDelete chatCreate chatDeleteAll chatRename chatDelete chatSend",
	"chatDecide chatStop chatContinue chatSeen houseReviewRun houseReviewKnow houseReviewUnknow",
	"notesCreate notesUpdate notesAccept notesDelete learnedSkillDecide",
	// A person's decision: what it decides on said what it touches when it was asked for.
	"approvalsApprove approvalsReject",
	// Shows a command or ends one: running it is what touches.
	"machineCommandPreview machineCommandStop",
	// Something new, or something nobody can mark.
	"kumaImport discoveredAccept discoveredDismiss ignoredStop agentsEnroll devicesPatch devicesDelete",
	// Only reads or checks.
	"discoveryScan networkScan monitorsCheck pushPost machineCheck containerFilePreview reposRefresh reposCheck updatesCheck",
)
