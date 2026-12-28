package diagnose

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestErrorsOfTheLastDay(t *testing.T) {
	h := newHouse("").works()
	var log []m
	add := func(n int, ago time.Duration, text string) {
		for i := range n {
			log = append(log, line(now.Add(-ago+time.Duration(i)*time.Minute), strings.ReplaceAll(text, "#", fmt.Sprint(100+i))))
		}
	}
	add(1, 30*time.Hour, "[error] too old to tell")
	add(3, 9*time.Hour, "2026-12-01 03:00:00 [error] import # timed out")
	add(9, 8*time.Hour, "[WARN] download # rejected with password=hunter#hunter")
	add(1, 7*time.Hour, `{"level":"error","msg":"no room for issue #"}`)
	add(20, 6*time.Hour, "[info] import # retried after an error")
	add(20, 5*time.Hour, "import # done with 0 errors, error=null")
	add(20, 4*time.Hour, "GET /terrible/# 200")
	h.logs["1:app"] = log
	for _, by := range []Subject{{"monitor", "5"}, {"container", "1:app"}} {
		rep := ask(t, h, by.Kind, by.ID)
		all := joined(rep.LastDay)
		if len(rep.LastDay) != 3 || len(rep.Abnormal) > 0 || len(rep.Unread) > 0 ||
			!strings.Contains(rep.LastDay[0], "container 1:app · 3 times, the first at "+now.Add(-9*time.Hour).Local().Format(stamp)+": 2026-12-01 03:00:00 [error] import 102 timed out") ||
			!strings.HasPrefix(rep.LastDay[0], now.Add(-9*time.Hour+2*time.Minute).Local().Format(stamp)) ||
			!strings.Contains(rep.LastDay[1], "once: ") || !strings.Contains(rep.LastDay[1], "no room") ||
			!strings.Contains(rep.LastDay[2], "9 times") || strings.Contains(all, "hunter") {
			t.Errorf("%s:\n%s", by.Kind, text(rep))
		}
	}
	// Five at most, and it says that there are others.
	for _, word := range []string{"one", "two", "three", "four"} {
		add(2, time.Hour, "[error] "+word)
	}
	h.logs["1:app"] = log
	if rep := ask(t, h, "container", "1:app"); len(rep.LastDay) != 6 || !strings.Contains(rep.LastDay[5], "and 2 other messages") || strings.Contains(joined(rep.LastDay), "WARN") {
		t.Error(text(rep))
	}
	// When it fails, the log of the failure is what counts.
	h.monitor(5, m{"status": "down", "statusSince": broke})
	if rep := ask(t, h, "container", "1:app"); len(rep.LastDay) > 0 {
		t.Error(text(rep))
	}
}

func TestDayThatDoesNotFit(t *testing.T) {
	h := newHouse("").works()
	for i := range 2500 {
		h.logs["1:app"] = append(h.logs["1:app"], line(now.Add(-10*time.Hour+time.Duration(i)*time.Second), "[error] it went wrong"))
	}
	rep := askOf(t, newest{house: h}, "container", "1:app")
	from := now.Add(-10*time.Hour + 500*time.Second).Local().Format(stamp)
	if all := joined(rep.LastDay); !strings.Contains(all, "2000 times") || !strings.Contains(all, "not the whole 24 h were read, so there may be more: only the last 2000 lines with “err”, from "+from) {
		t.Error(text(rep))
	}
	rep = askOf(t, newest{house: h, tail: 10}, "container", "1:app")
	if all := joined(rep.LastDay); !strings.Contains(all, "10 times") || !strings.Contains(all, "there may be more. Looked through the last 10 lines") {
		t.Error(text(rep))
	}
}

// An app that shares the compose project is not something it depends on.
func TestSameProjectIsNotADependency(t *testing.T) {
	h := newHouse("").works()
	h.container("app-mail", "running", 0, nil)
	h.routes["/homelab/nodes/ctr:1:app"] = m{"edges": []m{{"from": "ctr:1:app", "to": "ctr:1:app-db", "kind": "depends_on"}}}
	rep := ask(t, h, "container", "1:app")
	if d, p := joined(rep.Depends), joined(rep.Project); !strings.Contains(d, "container 1:app-db · depends on: running") || strings.Contains(d, "app-mail") ||
		!strings.Contains(p, "container 1:app-mail · same project: running") || strings.Contains(p, "app-db") {
		t.Error(text(rep))
	}
	// Those it read again and found well say it too.
	h = newHouse("HTTP 500")
	h.container("app-mail", "running", 0, nil)
	h.routes["/containers/1:app-mail/detail"] = detail("running", 0, nil)
	if rep = ask(t, h, "container", "1:app"); !strings.Contains(rep.Working, "same project: container 1:app-mail: running") {
		t.Error(text(rep))
	}
}
