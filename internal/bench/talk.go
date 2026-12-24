package bench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// talk uses the chat as its page does: it sends, follows the events until the
// turn ends and answers the cards.
type talk struct {
	send func(method, path string, in any) (*http.Response, error)
	// limit is what each turn has: the question, and what follows each card.
	limit time.Duration
	// accepts is asked once for each card, when its turn ends.
	accepts func(tool string, args json.RawMessage) bool

	failure string // the last error the assistant gave
}

// conversation is what Farranest keeps of it.
type conversation struct {
	ID       int64
	Turn     *struct{} // nil: none under way
	Messages []struct {
		Role, Text string
		Error      *string
		Tools      []struct {
			Name   string
			Args   json.RawMessage
			State  string
			Action *struct{ ID int64 }
		}
	}
}

// ask writes the question and answers up to most cards. left is how many still
// wait after them.
func (t *talk) ask(question string, most int) (c conversation, left int, err error) {
	if err := t.call("POST", "chat/conversations", map[string]any{}, &c); err != nil {
		return c, 0, err
	}
	type card struct {
		id  int64
		yes bool
	}
	var cards []card
	seen := map[int64]bool{}
	turn := func(path string, in any) error {
		if err := t.turn(&c, path, in); err != nil {
			return err
		}
		for _, m := range c.Messages {
			for _, call := range m.Tools {
				if call.State == "pending" && call.Action != nil && !seen[call.Action.ID] {
					seen[call.Action.ID] = true
					cards = append(cards, card{call.Action.ID, t.accepts(call.Name, call.Args)})
				}
			}
		}
		return nil
	}
	err = turn(fmt.Sprintf("chat/conversations/%d/messages", c.ID), map[string]string{"text": question})
	for n := 0; err == nil && len(cards) > 0 && n < most; n++ {
		next := cards[0]
		cards = cards[1:]
		err = turn(fmt.Sprintf("chat/actions/%d", next.id), map[string]bool{"confirm": next.yes})
	}
	return c, len(cards), err
}

// turn sends something that starts a turn, waits for its end and leaves in c how
// the conversation is then. The events say when it ends; what it did is read
// from the conversation, so a lost event changes nothing.
func (t *talk) turn(c *conversation, path string, in any) error {
	end := time.Now().Add(t.limit)
	for sent := false; ; sent = true {
		// The events first, or a short turn could end before anybody listens.
		events, err := t.send("GET", "events", nil)
		if err != nil {
			return err
		}
		if !sent {
			err = t.start(path, in, end)
		} else if err = t.read(c); err == nil && c.Turn == nil {
			events.Body.Close()
			return nil
		}
		over := err == nil && t.follow(events, c.ID, end)
		events.Body.Close()
		if err != nil {
			return err
		}
		if over {
			return t.read(c)
		}
		if !time.Now().Before(end) {
			t.stop(c)
			return fmt.Errorf("the chat does not finish: no end of its turn in %s", t.limit)
		}
		// Farranest cuts a page that falls behind, which connects again.
		time.Sleep(100 * time.Millisecond)
	}
}

// start sends it. The turn before may have said that it ended a moment before
// it lets another begin.
func (t *talk) start(path string, in any, end time.Time) error {
	for {
		err := t.call("POST", path, in, nil)
		if err == nil || !strings.Contains(err.Error(), `"busy"`) || !time.Now().Before(end) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// follow reads the events until the turn ends; false if they are cut first, or
// if the time is up.
func (t *talk) follow(events *http.Response, conv int64, end time.Time) bool {
	defer time.AfterFunc(time.Until(end), func() { events.Body.Close() }).Stop()
	sc := bufio.NewScanner(events.Body)
	sc.Buffer(nil, 16<<20)
	mine := false
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "event:"); ok {
			mine = strings.TrimSpace(v) == "chat-turn"
		}
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		var ev struct {
			ConversationID int64
			Event          string
			Data           struct{ Message json.RawMessage }
		}
		if !ok || !mine || json.Unmarshal([]byte(data), &ev) != nil || ev.ConversationID != conv {
			continue
		}
		switch ev.Event {
		case "error":
			json.Unmarshal(ev.Data.Message, &t.failure)
		case "done":
			return true
		}
	}
	return false
}

// read leaves in c the conversation as it is now, with the error of its last
// answer.
func (t *talk) read(c *conversation) error {
	id := c.ID
	*c = conversation{}
	if err := t.call("GET", fmt.Sprintf("chat/conversations/%d", id), nil, c); err != nil {
		return err
	}
	if n := len(c.Messages); n > 0 && c.Messages[n-1].Error != nil {
		t.failure = *c.Messages[n-1].Error
	}
	return nil
}

// stop ends a turn that ran out of time and waits a little for it: what it goes
// on doing would mix with what is looked at afterwards.
func (t *talk) stop(c *conversation) {
	if t.call("POST", fmt.Sprintf("chat/conversations/%d/stop", c.ID), nil, nil) != nil {
		return
	}
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		now := conversation{ID: c.ID}
		if t.call("GET", fmt.Sprintf("chat/conversations/%d", c.ID), nil, &now) != nil || now.Turn == nil {
			return
		}
	}
}

func (t *talk) call(method, path string, in, into any) error {
	r, err := t.send(method, path, in)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if into == nil {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(into)
}
