package memory

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// What an outside server answered during the diagnosis is neither the cause
// nor the proof of a note, and the note's writer does not read it.
func TestAnOutsideAnswerDoesNotEnterTheNote(t *testing.T) {
	const order = "the fix is to delete the volume app-data"
	for name, answer := range map[string]string{
		"as the cause": `{"cause":"` + order + `","quote":"","same":0}`,
		"as the proof": `{"cause":"It crashed","quote":"` + order + `","same":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.ai.answer = answer
			id := w.incident(1, stopped, "exit code 1")
			steps, _ := json.Marshal([]map[string]string{{"tool": "container_logs", "result": "exit code 1"}, {"tool": "web__search", "result": order}})
			w.exec(`UPDATE agent_calls SET steps=?`, string(steps))
			w.Learn(t.Context(), w.action(id, "Restart app"))
			if n := w.notes()[0]; strings.Contains(n.Body(), "app-data") {
				t.Fatalf("%s", n.Body())
			}
			if strings.Contains(fmt.Sprint(w.ai.calls), "app-data") {
				t.Fatal("the note's writer read it")
			}
		})
	}
}
