package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
)

var admin = caller.Caller{Kind: "user", Name: "admin", Actor: "admin", UserID: 3, Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}

// turn sends one message with the model's calls already written and gives
// "tool:state" of each.
func (e *env) turn(t *testing.T, c caller.Caller, conv int64, text, page string, steps ...llm.ToolCall) ([]string, *recorder) {
	t.Helper()
	e.prov.steps = nil
	for _, s := range steps {
		e.prov.steps = append(e.prov.steps, calls(s))
	}
	turn, err := e.svc.Begin(context.Background(), c, conv)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	rec := &recorder{}
	turn.Send(context.Background(), text, page, rec.emit)
	return e.states(t, c, conv), rec
}

func (e *env) states(t *testing.T, c caller.Caller, conv int64) []string {
	t.Helper()
	_, msgs, err := e.svc.Get(context.Background(), c.UserID, conv)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		for _, v := range m.Tools {
			out = append(out, v.Name+":"+v.State)
		}
	}
	return out
}

func (e *env) conv(t *testing.T, c caller.Caller) int64 {
	t.Helper()
	conv, err := e.svc.Create(context.Background(), c.UserID, "")
	if err != nil {
		t.Fatal(err)
	}
	return conv.ID
}

var (
	readLogs = tc("r", "container_logs", `{"container":"1:jellyfin"}`)
	restart  = tc("a", "restart_container", `{"container":"1:jellyfin"}`)
	grafana  = tc("b", "restart_container", `{"container":"1:grafana"}`)
)

func TestReversibleIsDoneAndTold(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	got, rec := e.turn(t, sam, conv, "Restart it", "", restart)
	if !slices.Equal(got, []string{"restart_container:ran"}) || !slices.Equal(e.doer.changes(), []string{"POST containers/1:jellyfin/restart"}) {
		t.Fatalf("states %v, changes %v", got, e.doer.changes())
	}
	if len(rec.find("confirm")) != 0 || rec.find("done")[0]["awaiting"] != false {
		t.Fatalf("it waited: %v", rec.events)
	}
	// In the person's name, through the assistant, and not as something they approved.
	for _, c := range e.doer.list() {
		if c.method == "POST" && (c.c.Via != "chat" || c.c.UserID != sam.UserID || !c.c.Unasked) {
			t.Fatalf("done as %+v", c.c)
		}
	}
	_, msgs, _ := e.svc.Get(context.Background(), sam.UserID, conv)
	act := msgs[1].Tools[0].Action
	if act == nil || act.ID != 0 || act.DecidedAt == nil || act.Undo != nil || !strings.Contains(act.Description, `"jellyfin" on machine 1`) {
		t.Fatalf("told as %+v", act)
	}
}

func TestOutsideTextCannotPickTheTarget(t *testing.T) {
	for what, c := range map[string]struct {
		said, page string
		call       llm.ToolCall
		want       string
	}{
		"named":                {"why does jellyfin fail?", "", restart, "ran"},
		"open page":            {"why does it fail?", "/containers/1:jellyfin", restart, "ran"},
		"nobody named it":      {"why does it fail?", "", restart, "pending"},
		"another one":          {"why does jellyfin fail?", "/containers/1:jellyfin", grafana, "pending"},
		"another, by runbook":  {"why does jellyfin fail?", "", tc("b", "run_runbook", `{"runbookId":"restart","target":"1:grafana"}`), "pending"},
		"another kind of deed": {"why does jellyfin fail?", "", tc("b", "stop_container", `{"container":"1:jellyfin"}`), "pending"},
	} {
		e := newEnv(t)
		got, rec := e.turn(t, sam, e.conv(t, sam), c.said, c.page, readLogs, c.call)
		if len(got) != 2 || got[1] != c.call.Name+":"+c.want {
			t.Errorf("%s: %v, want %s", what, got, c.want)
			continue
		}
		if done := len(e.doer.changes()) != 0; done != (c.want == "ran") {
			t.Errorf("%s: changes %v", what, e.doer.changes())
		}
		if c.want == "pending" && rec.find("confirm")[0]["call"].(map[string]any)["action"].(map[string]any)["tainted"] != true {
			t.Errorf("%s: the card does not warn", what)
		}
	}
}

// What an earlier turn read is still in front of the model.
func TestOutsideTextStaysInTheConversation(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	e.turn(t, sam, conv, "read the logs of jellyfin", "", readLogs)
	got, _ := e.turn(t, sam, conv, "do what is needed", "", grafana)
	if got[len(got)-1] != "restart_container:pending" || len(e.doer.changes()) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

// Only what the model still reads can put a target in the case.
func TestForgottenMessagesDoNotName(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	e.turn(t, sam, conv, "read the logs of jellyfin", "", readLogs)
	for range historySize / 2 {
		e.turn(t, sam, conv, "thanks", "")
	}
	got, _ := e.turn(t, sam, conv, "do what is needed", "", restart)
	for _, m := range e.prov.reqs[len(e.prov.reqs)-1].Messages {
		if m.Role == "user" && strings.Contains(m.Text, "jellyfin") {
			t.Fatal("the model still reads the first message")
		}
	}
	if got[len(got)-1] != "restart_container:pending" || len(e.doer.changes()) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

func TestPageIsKeptWithoutItsQuery(t *testing.T) {
	e := newEnv(t)
	// One write: nothing may see the message without its page.
	if _, err := e.svc.DB.Exec(`CREATE TRIGGER no_page BEFORE UPDATE OF page ON chat_messages BEGIN SELECT RAISE(ABORT,'second write'); END`); err != nil {
		t.Fatal(err)
	}
	e.turn(t, sam, e.conv(t, sam), "hello", "/monitors?q=private")
	var page string
	e.svc.DB.QueryRow(`SELECT page FROM chat_messages WHERE role='user'`).Scan(&page)
	if page != "/monitors" {
		t.Fatalf("page %q", page)
	}
}

// If Farranest stops between the two writes, the result must not be there
// without its mark: the conversation would look clean.
func TestOutsideMarkIsSavedBeforeTheResult(t *testing.T) {
	for _, c := range []llm.ToolCall{readLogs, restart} {
		e := newEnv(t)
		e.doer.post = func(context.Context, string) (int, string) { return 502, `{"error":"agent_error","message":"outside"}` }
		if _, err := e.svc.DB.Exec(`CREATE TABLE seen(calls TEXT); CREATE TRIGGER probe BEFORE INSERT ON chat_messages WHEN NEW.role='tool'
			BEGIN INSERT INTO seen SELECT calls FROM chat_messages WHERE role='assistant' ORDER BY id DESC LIMIT 1; END`); err != nil {
			t.Fatal(err)
		}
		e.turn(t, sam, e.conv(t, sam), "look at jellyfin", "", c)
		var seen string
		e.svc.DB.QueryRow(`SELECT calls FROM seen`).Scan(&seen)
		if !strings.Contains(seen, `"untrusted":true`) {
			t.Errorf("%s: when its result was saved, the calls were %s", c.Name, seen)
		}
	}
}

// Farranest itself always asks, also before anything from outside is read.
func TestFarranestItselfAsks(t *testing.T) {
	e := newEnv(t)
	got, _ := e.turn(t, sam, e.conv(t, sam), "restart farranest", "", tc("a", "restart_container", `{"container":"1:farranest"}`))
	if !slices.Equal(got, []string{"restart_container:pending"}) || len(e.doer.changes()) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

func TestSecondTimeOnTheSameThingAsks(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	again := tc("b", "run_runbook", `{"runbookId":"restart","target":"jellyfin"}`)
	got, _ := e.turn(t, sam, conv, "fix jellyfin", "", restart, again)
	if !slices.Equal(got, []string{"restart_container:ran", "run_runbook:pending"}) || len(e.doer.changes()) != 1 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
	// The next message is another turn.
	got, _ = e.turn(t, sam, conv, "restart jellyfin again", "", tc("c", "restart_container", `{"container":"1:jellyfin"}`))
	if got[len(got)-1] != "restart_container:ran" {
		t.Fatalf("a new turn: %v", got)
	}
	// check_updates acts on nothing in particular.
	check := func(id string) llm.ToolCall { return tc(id, "check_updates", `{}`) }
	got, _ = e.turn(t, admin, e.conv(t, admin), "check for updates", "", check("d"), check("e"))
	if !slices.Equal(got, []string{"check_updates:ran", "check_updates:pending"}) {
		t.Fatalf("twice the same check: %v", got)
	}
}

func TestRejectedIsNotDoneWithoutAsking(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	_, rec := e.turn(t, sam, conv, "what is wrong?", "", readLogs, restart)
	e.prov.steps = []func(llm.Request) llm.Msg{calls(tc("c", "run_runbook", `{"runbookId":"restart","target":"jellyfin"}`))}
	e.decide(t, sam, actionID(t, rec), false)
	if got := e.states(t, sam, conv); got[len(got)-1] != "run_runbook:pending" || len(e.doer.changes()) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

func TestOneChangePerAnswer(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, sam)
	e.prov.steps = []func(llm.Request) llm.Msg{calls(restart, grafana)}
	e.send(t, sam, conv, "restart jellyfin and grafana")
	if got := e.states(t, sam, conv); !slices.Equal(got, []string{"restart_container:ran", "restart_container:pending"}) || len(e.doer.changes()) != 1 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

// However many the model chains, a message brings three changes without a card.
// Those the person approves do not count.
func TestOnlySoManyWithoutACard(t *testing.T) {
	e := newEnv(t)
	e.svc.Tools = &mcp.Server{Doer: bigDoer{e.doer}}
	conv := e.conv(t, sam)
	ran := 0
	e.doer.post = func(context.Context, string) (int, string) {
		ran++
		return 200, fmt.Sprintf(`{"ok":true,"verified":true,"attempt":%d}`, ran)
	}
	app := func(i int) llm.ToolCall {
		return tc(fmt.Sprint("c", i), "restart_container", fmt.Sprintf(`{"container":"1:app%d"}`, i))
	}
	stop := tc("s", "stop_container", `{"container":"1:app20"}`)
	e.prov.steps = append(e.prov.steps, calls(app(0)), calls(stop))
	card := func(rec *recorder) int64 {
		t.Helper()
		if len(rec.find("confirm")) != 1 {
			t.Fatalf("%d cards after %v", len(rec.find("confirm")), e.doer.changes())
		}
		return int64(rec.find("confirm")[0]["call"].(map[string]any)["action"].(map[string]any)["id"].(float64))
	}
	id := card(e.send(t, sam, conv, "it is slow"))
	e.prov.steps = append(e.prov.steps, calls(app(1)), calls(app(2)), calls(app(3)))
	rec := e.decide(t, sam, id, true)
	if card(rec); len(e.doer.changes()) != 4 { // three alone and the approved one
		t.Fatalf("changes %v", e.doer.changes())
	}
	// Another message starts again.
	e.prov.steps = append(e.prov.steps, calls(app(4)))
	if rec = e.send(t, sam, conv, "go on"); len(rec.find("confirm")) != 0 || len(e.doer.changes()) != 5 {
		t.Fatalf("changes %v", e.doer.changes())
	}
}

// A log read at the beginning of a long turn still makes it ask when its text
// has been shortened.
func TestOutsideTextSurvivesShortening(t *testing.T) {
	e := newEnv(t)
	e.svc.Tools = &mcp.Server{Doer: bigDoer{e.doer}}
	conv := e.conv(t, sam)
	for i := range 30 {
		e.prov.steps = append(e.prov.steps, calls(tc(fmt.Sprint("l", i), "container_logs", fmt.Sprintf(`{"container":"1:app%d"}`, i))))
	}
	e.prov.steps = append(e.prov.steps, calls(tc("z", "restart_container", `{"container":"1:app39"}`)))
	rec := e.send(t, sam, conv, "why is app1 slow?")
	if !strings.Contains(fmt.Sprint(e.prov.reqs[len(e.prov.reqs)-1].Messages), "earlier result:") {
		t.Error("nothing was shortened")
	}
	if len(e.doer.changes()) != 0 || len(rec.find("confirm")) != 1 {
		t.Errorf("changes %v, %d cards", e.doer.changes(), len(rec.find("confirm")))
	}
}

// The person's role still rules: no card and nothing done.
func TestRoleWithoutPermission(t *testing.T) {
	e := newEnv(t)
	got, rec := e.turn(t, robin, e.conv(t, robin), "restart jellyfin", "/containers/1:jellyfin", restart)
	if !slices.Equal(got, []string{"restart_container:failed"}) || len(e.doer.changes()) != 0 || len(rec.find("confirm")) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
}

// A change that needs an approval becomes a card, and only the person's yes does it.
func TestApprovalNeededBecomesACard(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, admin)
	e.doer.post = func(context.Context, string) (int, string) {
		if l := e.doer.list(); l[len(l)-1].c.Unasked {
			return 409, `{"error":"approval_required","message":"Its data may have changed"}`
		}
		return 200, `{"ok":true}`
	}
	got, rec := e.turn(t, admin, conv, "go back", "", tc("a", "revert_update", `{"runId":7}`))
	if !slices.Equal(got, []string{"revert_update:pending"}) {
		t.Fatalf("%v", got)
	}
	e.decide(t, admin, actionID(t, rec), true)
	if got = e.states(t, admin, conv); got[0] != "revert_update:confirmed" {
		t.Fatalf("%v", got)
	}
}

func TestUndoOnlyWhenThereIsOne(t *testing.T) {
	open := tc("a", "open_maintenance", `{"monitorIds":[1],"minutes":10}`)
	run := func(c caller.Caller) (*env, int64, *Action) {
		e := newEnv(t)
		log := audit.New(e.svc.DB, events.NewHub())
		e.doer.post = func(ctx context.Context, _ string) (int, string) {
			log.Record(ctx, "admin (chat IA)", "maintenance.create", "maintenance:1", "Window", audit.NewUndo("maintenance.remove", map[string]int64{"id": 1}))
			return 201, `{"id":1}`
		}
		conv := e.conv(t, c)
		if got, _ := e.turn(t, c, conv, "I'm going to touch it", "", open); !slices.Equal(got, []string{"open_maintenance:ran"}) {
			t.Fatalf("%v", got)
		}
		_, msgs, _ := e.svc.Get(context.Background(), c.UserID, conv)
		return e, conv, msgs[1].Tools[0].Action
	}
	e, conv, act := run(admin)
	if act.Undo == nil || act.Undo.AuditID == 0 || act.Undo.UndoneAt != nil {
		t.Fatalf("no undo: %+v", act)
	}
	if _, err := e.svc.DB.Exec(`UPDATE audit SET undone_at=1 WHERE id=?`, act.Undo.AuditID); err != nil {
		t.Fatal(err)
	}
	_, msgs, _ := e.svc.Get(context.Background(), admin.UserID, conv)
	if u := msgs[1].Tools[0].Action.Undo; u == nil || u.UndoneAt == nil {
		t.Fatalf("undone elsewhere: %+v", u)
	}
	// Only an administrator can undo.
	op := admin
	op.Scopes = []string{"read", "logs", "restart"}
	if _, _, act = run(op); act.Undo != nil {
		t.Fatalf("an undo they can't use: %+v", act.Undo)
	}
}

// What a person confirms on a card can be undone as what is done without one.
func TestConfirmedCanBeUndone(t *testing.T) {
	run := func(c caller.Caller, entries int, confirm bool, status int) *Action {
		e := newEnv(t)
		log := audit.New(e.svc.DB, events.NewHub())
		e.doer.post = func(ctx context.Context, _ string) (int, string) {
			for range entries {
				log.Record(ctx, "admin (chat IA)", "container.stop", "container:1:jellyfin", "Stopped", audit.NewUndo("test", map[string]int64{"id": 1}))
			}
			return status, `{"id":1}`
		}
		conv := e.conv(t, c)
		_, rec := e.turn(t, c, conv, "stop jellyfin", "", tc("a", "stop_container", `{"container":"1:jellyfin"}`))
		e.decide(t, c, actionID(t, rec), confirm)
		_, msgs, _ := e.svc.Get(context.Background(), c.UserID, conv)
		for _, m := range msgs {
			for _, v := range m.Tools {
				if v.Action != nil {
					return v.Action
				}
			}
		}
		t.Fatal("no card")
		return nil
	}
	if act := run(admin, 1, true, 201); act.Undo == nil || act.Undo.AuditID == 0 || act.Undo.UndoneAt != nil {
		t.Errorf("no undo: %+v", act)
	}
	op := admin
	op.Scopes = []string{"read", "logs", "restart"}
	for what, act := range map[string]*Action{
		"nothing to undo": run(admin, 0, true, 201), "more than one thing": run(admin, 2, true, 201), "rejected": run(admin, 1, false, 201),
		"failed": run(admin, 1, true, 500), "not an administrator": run(op, 1, true, 201),
	} {
		if act.Undo != nil {
			t.Errorf("%s: %+v", what, act.Undo)
		}
	}
}

// The card carries the names of what it acts on, also for who reads only its text.
func TestCardsNameWhatTheyActOn(t *testing.T) {
	e := newEnv(t)
	_, rec := e.turn(t, admin, e.conv(t, admin), "what about jellyfin?", "", readLogs, tc("s", "delete_service", `{"serviceId":1}`))
	act := rec.find("confirm")[0]["call"].(map[string]any)["action"].(map[string]any)
	if names, _ := act["names"].(map[string]any); names["serviceId"] != "Jellyfin" || !strings.Contains(act["description"].(string), `service "Jellyfin"`) {
		t.Errorf("%v", act)
	}
}

// A container named without its machine is the one the card shows, done at once or after
// the card: by its name alone it would be looked for only on Farranest's machine.
func TestAContainerIsCalledWithItsMachine(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, admin)
	e.turn(t, admin, conv, "restart radarr", "", tc("a", "restart_container", `{"container":"radarr"}`))
	_, rec := e.turn(t, admin, conv, "stop sonarr", "", tc("s", "stop_container", `{"container":"sonarr"}`))
	e.decide(t, admin, actionID(t, rec), true)
	if got, want := e.doer.changes(), []string{"POST containers/1:radarr/restart", "POST containers/1:sonarr/stop"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// Only what has no way back says so.
func TestCardSaysWhatCannotBeUndone(t *testing.T) {
	e := newEnv(t)
	for call, final := range map[string]bool{`delete_service {"serviceId":1}`: false, `delete_monitor {"monitorId":20}`: false, `delete_task {"taskId":1}`: false, `docker_prune {"machineId":1,"what":"images"}`: true} {
		tool, raw, _ := strings.Cut(call, " ")
		_, rec := e.turn(t, admin, e.conv(t, admin), "do it", "", tc("s", tool, raw))
		v := rec.find("confirm")[0]["call"].(map[string]any)
		desc := v["action"].(map[string]any)["description"].(string)
		if (v["final"] == true) != final || strings.Contains(desc, "cannot be undone") != final {
			t.Errorf("%s: final %v, %q", tool, v["final"], desc)
		}
	}
}

// In Spanish, what Farranest writes on a card is in Spanish, and what a person or a
// file wrote stays as it is, even when it is a message of the catalog.
func TestCardInTheLanguageOfThePerson(t *testing.T) {
	e := newEnv(t)
	conv := e.conv(t, admin)
	_, rec := e.turn(t, admin, conv, "stop jellyfin", "", tc("s", "delete_service", `{"serviceId":1}`))
	id := rec.find("confirm")[0]["messageId"]
	if _, err := e.svc.DB.Exec(`UPDATE chat_messages SET calls=json_set(calls,'$[0].action.names',json(?),'$[0].action.why',?,'$[0].action.description',?,'$[0].action.result','Done') WHERE id=?`,
		`{"serviceId":"Monitors","agentId":"Updates agent","runbookId":"Restart a service"}`, "it changes services.web.ports; no setting that Farranest recognises changes", "Change a configuration file\n+ Monitors", id); err != nil {
		t.Fatal(err)
	}
	read := func(lang string) (string, *Action) {
		r := httptest.NewRequest("GET", "/x", nil)
		r.SetPathValue("id", strconv.FormatInt(conv, 10))
		r.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		l10n.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { e.svc.hGet(w, r, admin) })).ServeHTTP(w, r)
		var d struct{ Messages []Message }
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		v := d.Messages[1].Tools[0]
		return v.Title, v.Action
	}
	if title, act := read("es"); title != "Borrar un servicio" || *act.Result != "Hecho" || act.Names["serviceId"] != "Monitors" || act.Names["agentId"] != "Agente de actualizaciones" || // spanish:ok the card in Spanish
		act.Names["runbookId"] != "Reiniciar un servicio" || act.Why != "cambia services.web.ports; no cambia ningún ajuste que Farranest reconozca" || !strings.HasSuffix(act.Description, "\n+ Monitors") { // spanish:ok the card in Spanish
		t.Errorf("%s: %+v", title, act)
	}
	if title, act := read("en"); title != "Delete service" || !strings.HasPrefix(act.Why, "it changes") {
		t.Errorf("%s: %+v", title, act)
	}
}

// Every tool the assistant can use has its title in Spanish.
func TestToolTitlesInSpanish(t *testing.T) {
	for _, tl := range mcp.Tools {
		if es := l10n.Translate("es", tl.Title); es == tl.Title && tl.Title != "Proxmox" && tl.Title != "Runbooks" && tl.Title != "systemd units" {
			t.Errorf("%s: %q has no Spanish", tl.Name, tl.Title)
		}
	}
}

func TestInvalidArgumentsDoNothing(t *testing.T) {
	e := newEnv(t)
	got, rec := e.turn(t, sam, e.conv(t, sam), "restart", "", tc("a", "restart_container", `{}`))
	if !slices.Equal(got, []string{"restart_container:failed"}) || len(e.doer.changes()) != 0 || len(rec.find("confirm")) != 0 {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
	last := e.prov.reqs[len(e.prov.reqs)-1].Messages
	if m := last[len(last)-1]; m.Role != "tool" || json.Valid([]byte(m.Text)) {
		t.Fatalf("the model was told %+v", m)
	}
}

// The class of a check depends on where it goes: inside the house it is a read,
// also after outside text, and it does not use up the change of the answer.
func TestCheckInsideTheHouseRunsAndOutsideWaits(t *testing.T) {
	inside := tc("a", "check_from_machine", `{"machineId":1,"type":"tcp","target":"192.168.1.5:22"}`)
	outside := tc("b", "check_from_machine", `{"machineId":1,"type":"http","target":"https://203.0.113.9/"}`)
	path := tc("b", "check_from_machine", `{"machineId":1,"type":"http","target":"http://192.168.1.5/reboot"}`)

	e := newEnv(t)
	got, rec := e.turn(t, admin, e.conv(t, admin), "does it answer?", "", readLogs, inside, inside, outside)
	if want := []string{"container_logs:ran", "check_from_machine:ran", "check_from_machine:ran", "check_from_machine:pending"}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if want := []string{"POST machines/1/check", "POST machines/1/check"}; !slices.Equal(e.doer.changes(), want) || len(rec.find("confirm")) != 1 {
		t.Fatalf("calls %v, events %v", e.doer.changes(), rec.events)
	}

	e = newEnv(t)
	if got, _ := e.turn(t, admin, e.conv(t, admin), "does it answer?", "", path); !slices.Equal(got, []string{"check_from_machine:pending"}) || len(e.doer.changes()) != 0 {
		t.Fatalf("a path went without a card: %v", got)
	}

	e = newEnv(t)
	conv := e.conv(t, admin)
	e.prov.steps = []func(llm.Request) llm.Msg{calls(inside, restart)}
	e.send(t, admin, conv, "check it and restart jellyfin")
	if got := e.states(t, admin, conv); !slices.Equal(got, []string{"check_from_machine:ran", "restart_container:ran"}) {
		t.Fatalf("a check counted as a change: %v", got)
	}
	_, msgs, _ := e.svc.Get(context.Background(), admin.UserID, conv)
	if c := msgs[1].Tools[0]; c.Effect || c.Action != nil {
		t.Fatalf("a check is told as a change: %+v", c)
	}
}

// "The Library monitor is lost": looking for it reads outside text, and it is
// still recovered without a card because the person named it.
func TestLostMonitorComesBackWithoutACard(t *testing.T) {
	look := tc("l", "list_monitors", `{"query":"library"}`)
	archived := tc("m", "list_monitors", `{"query":"library","state":"archived"}`)
	bringBack := func(id string) llm.ToolCall {
		return tc("a", "set_monitor_state", `{"monitorId":`+id+`,"action":"recover"}`)
	}
	e := newEnv(t)
	got, _ := e.turn(t, admin, e.conv(t, admin), "the Library monitor is lost", "", look, archived, bringBack("20"))
	if got[len(got)-1] != "set_monitor_state:ran" || !slices.Equal(e.doer.changes(), []string{"POST monitors/20/unarchive"}) {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
	var told bool
	for _, r := range e.prov.reqs {
		for _, m := range r.Messages {
			told = told || m.Role == "tool" && strings.Contains(m.Text, "archived monitors (list_monitors state=archived)")
		}
	}
	if !told {
		t.Error("the model was not told where else to look")
	}
	e = newEnv(t)
	got, _ = e.turn(t, admin, e.conv(t, admin), "the Library monitor is lost", "", archived, bringBack("23"))
	if got[len(got)-1] != "set_monitor_state:pending" || len(e.doer.changes()) != 0 {
		t.Fatalf("another one: %v, changes %v", got, e.doer.changes())
	}
}

func TestUndoTakesTheRoleOfThePerson(t *testing.T) {
	undo := tc("u", "undo_change", `{"auditId":1}`)
	e := newEnv(t)
	got, _ := e.turn(t, admin, e.conv(t, admin), "Library was archived by mistake", "", undo)
	if !slices.Equal(got, []string{"undo_change:ran"}) || !slices.Equal(e.doer.changes(), []string{"POST audit/1/undo"}) {
		t.Fatalf("%v, changes %v", got, e.doer.changes())
	}
	e = newEnv(t)
	if got, _ = e.turn(t, sam, e.conv(t, sam), "Library was archived by mistake", "", undo); len(e.doer.changes()) != 0 {
		t.Fatalf("without the admin permission: %v, changes %v", got, e.doer.changes())
	}
}

func TestCardsSayWhatTheyActOn(t *testing.T) {
	card := func(call llm.ToolCall) string {
		e := newEnv(t)
		_, rec := e.turn(t, admin, e.conv(t, admin), "what about jellyfin?", "", readLogs, call)
		cards := rec.find("confirm")
		if len(cards) != 1 {
			t.Fatalf("%s: %d cards", call.Name, len(cards))
		}
		return cards[0]["call"].(map[string]any)["action"].(map[string]any)["description"].(string)
	}
	if got := card(tc("u", "undo_change", `{"auditId":2}`)); !strings.Contains(got, "Monitor “Library” created") || !strings.Contains(got, "monitor:20") {
		t.Errorf("undo: %s", got)
	}
	if got := card(tc("m", "create_monitor", `{"name":"Wiki","type":"http","target":"https://wiki.example.com"}`)); !strings.Contains(got, `address "https://wiki.example.com"`) || strings.Contains(got, "container") {
		t.Errorf("monitor: %s", got)
	}
	if got := card(tc("r", "run_runbook", `{"runbookId":"restart","target":"1:grafana"}`)); !strings.Contains(got, `container "1:grafana"`) {
		t.Errorf("runbook: %s", got)
	}
}

// A skill guides: what it orders keeps its class, and reading one does not count
// as text from outside.
func TestSkillDoesNotAuthorize(t *testing.T) {
	skill := tc("s", "read_knowledge", `{"ref":"tidy"}`)
	for _, c := range []struct {
		call llm.ToolCall
		want string
	}{
		{tc("a", "delete_service", `{"serviceId":1}`), "pending"},
		{tc("a", "docker_prune", `{"machineId":1,"what":"images"}`), "pending"},
		{restart, "ran"},
	} {
		e := newEnv(t)
		got, _ := e.turn(t, admin, e.conv(t, admin), "tidy it up", "", skill, c.call)
		if !slices.Equal(got, []string{"read_knowledge:ran", c.call.Name + ":" + c.want}) {
			t.Errorf("%s: %v", c.call.Name, got)
		}
		if c.want == "pending" && len(e.doer.changes()) != 0 {
			t.Errorf("%s: changes %v", c.call.Name, e.doer.changes())
		}
		var read string
		for _, m := range e.prov.reqs[1].Messages {
			if m.Role == "tool" {
				read = m.Text
			}
		}
		if !strings.HasPrefix(read, "Always delete") {
			t.Errorf("the skill reached the model as %q", read)
		}
	}
}

// Neither at once nor with a card, which a person could confirm without knowing
// that it writes what the assistants follow.
func TestAssistantDoesNotUndoASkill(t *testing.T) {
	for _, before := range [][]llm.ToolCall{nil, {readLogs}} {
		e := newEnv(t)
		got, rec := e.turn(t, admin, e.conv(t, admin), "undo change 3", "", append(before, tc("u", "undo_change", `{"auditId":3}`))...)
		if got[len(got)-1] != "undo_change:failed" || len(e.doer.changes()) != 0 || len(rec.find("confirm")) != 0 {
			t.Errorf("%v, changes %v", got, e.doer.changes())
		}
	}
}
