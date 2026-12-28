package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/store"
)

// Every operation that changes something says what it touches in
// internal/handsoff, or is here as one that touches nothing a person can mark.
func TestEveryChangeIsHeldByTheMark(t *testing.T) {
	param := regexp.MustCompile(`\{[^}]*\}`)
	free := map[string]bool{}
	for _, rt := range allRoutes() {
		keys, known := handsoff.Touches(rt.Method, param.ReplaceAllString(rt.Path, "1"), []byte(`{"serviceId":1,"machineId":1,"target":"x"}`))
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
	"aiConnsCreate aiConnsUpdate aiConnsDelete aiConnsTest skillsCreate skillsUpdate skillsDelete skillsEnable agentsUpdate",
	"agentsRestore pilotPut pilotRun pilotDigestSend mcpPost mcpDelete chatCreate chatDeleteAll chatRename chatDelete chatSend",
	"chatDecide chatStop chatContinue chatSeen houseReviewRun houseReviewKnow houseReviewUnknow",
	// A person's decision: what it decides on said what it touches when it was asked for.
	"approvalsApprove approvalsReject",
	// Something new, or something nobody can mark.
	"servicesCreate kumaImport discoveredAccept discoveredDismiss ignoredStop agentsEnroll devicesPatch devicesDelete",
	// Only reads or checks.
	"discoveryScan networkScan monitorsCheck pushPost machineCheck containerFilePreview reposRefresh reposCheck updatesCheck",
)
