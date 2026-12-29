package uptime

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func (h *house) id(name string) int64 {
	for _, v := range h.Views() {
		if v.Name == name {
			return v.ID
		}
	}
	h.t.Fatal("no " + name)
	return 0
}

func (h *house) apply(name string, o Outcome) {
	h.Apply(h.id(name), Observation{At: time.Now(), Outcome: o, Message: "x"})
	synctest.Wait()
}

func (h *house) window(d time.Duration, ids ...int64) int64 {
	now := time.Now()
	id, err := h.OpenWindow(context.Background(), Window{Name: "w", StartsAt: now, EndsAt: now.Add(d), MonitorIDs: ids})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// The job says it failed while its parent has one unconfirmed failure.
func TestJobFailsWhileParentIsInDoubt(t *testing.T) {
	for _, parentFalls := range []bool{false, true} {
		inHouse(t, func(h *house) {
			db := h.add(Config{Name: "db"})
			job := h.add(Config{Name: "copy", Type: "push", Interval: 86400, Retries: 1, ParentIDs: []int64{db.ID}})
			h.wait(time.Minute)
			h.push(job, "up")
			h.set(OutcomeFail, "db")
			h.apply("db", OutcomeFail)
			h.push(job, "down")
			if !parentFalls {
				h.set(OutcomeOK, "db")
			}
			h.wait(10 * time.Minute)
			h.set(OutcomeOK, "db")
			h.wait(20 * time.Hour)
			got := h.told()
			if !strings.Contains(got, "copy") {
				t.Errorf("parent falls %v: the failed copy is never told", parentFalls)
			}
		})
	}
}

// a shorter interval on a push monitor.
func TestShorterPushIntervalStartsAgain(t *testing.T) {
	inHouse(t, func(h *house) {
		job := h.add(Config{Name: "copy", Type: "push", Interval: 86400, Grace: 300})
		h.push(job, "up")
		h.wait(12 * time.Hour)
		cfg := job.Config
		cfg.Interval = 3600
		if _, err := h.Update(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		h.wait(time.Minute)
		h.want("a minute after making it hourly", "")
	})
}

// told Down, told Flapping, settles down in a window, recovers in it.
func TestFlappingThatEndsInAWindowIsTold(t *testing.T) {
	inHouse(t, func(h *house) {
		h.add(Config{Name: "app", Interval: 60, Retries: 1})
		h.wait(time.Minute)
		for i := 0; i < 4; i++ {
			h.set(OutcomeFail, "app")
			h.wait(time.Minute)
			h.set(OutcomeOK, "app")
			h.wait(time.Minute)
		}
		h.set(OutcomeFail, "app")
		h.wait(time.Minute)
		h.told()
		h.window(2 * time.Hour)
		h.wait(time.Hour)
		h.set(OutcomeOK, "app")
		h.wait(3 * time.Hour)
		got := h.told()
		if !strings.Contains(got, "Recovered") {
			t.Error("the end of the outage is never told")
		}
	})
}

// parent that goes degraded and up again and again.
func TestParentThatKeepsDegradingFreesItsChildren(t *testing.T) {
	inHouse(t, func(h *house) {
		srv := h.add(Config{Name: "server", Interval: 30, Retries: 1})
		h.add(Config{Name: "git", Interval: 60, ParentIDs: []int64{srv.ID}})
		h.wait(time.Minute)
		h.set(OutcomeFail, "server")
		h.wait(time.Minute)
		h.set(OutcomeFail, "git")
		h.wait(5 * time.Minute)
		h.told()
		var all []string
		for i := 0; i < 60; i++ {
			h.set(OutcomeOK, "server")
			h.wait(30 * time.Second)
			h.set(OutcomeDegraded, "server")
			h.wait(30 * time.Second)
			all = append(all, h.told())
		}
		got := strings.Join(all, "|")
		if !strings.Contains(got, "git") {
			t.Error("an hour with git down and never down parent: nobody told")
		}
	})
}

// heartbeat push every 5 min whose server reboots.
func TestFrequentPushHasItsTurnAfterAReboot(t *testing.T) {
	inHouse(t, func(h *house) {
		srv := h.add(Config{Name: "server"})
		job := h.add(Config{Name: "cron", Type: "push", Interval: 300, Grace: 60, ParentIDs: []int64{srv.ID}})
		h.wait(time.Minute)
		h.push(job, "up")
		h.set(OutcomeFail, "server")
		h.wait(15 * time.Minute)
		h.told()
		h.set(OutcomeOK, "server")
		h.wait(5 * time.Minute)
		h.push(job, "up")
		h.want("the cron signals at its next turn", "Recovered: server")
	})
}
