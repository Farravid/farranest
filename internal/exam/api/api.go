// Package api gives the exams' simulated homelabs the shapes of Farranest's
// own API, so an agent reads there what it would read in production.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/uptime"
)

// These mirror types httpapi keeps to itself; its TestExamShapes compares them.

type Service struct {
	ID           int64             `json:"id"`
	Name         string            `json:"name"`
	URL          string            `json:"url"`
	Group        string            `json:"group"`
	Icon         string            `json:"icon"`
	Description  string            `json:"description"`
	Source       string            `json:"source"`
	SourceRef    string            `json:"sourceRef"`
	MonitorID    *int64            `json:"monitorId"`
	Order        int               `json:"order"`
	CreatedAt    int64             `json:"createdAt"`
	Archived     bool              `json:"archived"`
	KeptMonitors []string          `json:"keptMonitors,omitempty"`
	LoginSet     string            `json:"loginSet"`
	GroupKey     string            `json:"groupKey"`
	Status       uptime.Status     `json:"status"`
	Uptime24h    *float64          `json:"uptime24h"`
	Latency      []float64         `json:"latency"`
	Update       map[string]string `json:"update"`
	Usage        *struct {
		CPUPct     *float64 `json:"cpuPct"`
		MemBytes   *uint64  `json:"memBytes"`
		Containers []string `json:"containers"`
	} `json:"usage"`
	Login *discovery.Login `json:"login"`
	Image string           `json:"image,omitempty"`
}

// Incident is one of the list.
type Incident struct {
	uptime.Incident
	Remediations []any `json:"remediations"`
	Escalated    bool  `json:"escalated"`
	Diagnoses    []any `json:"diagnoses"`
}

// IncidentDetail is one asked for by its id.
type IncidentDetail struct {
	Incident
	Service *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"service"`
	Monitor    *Monitor           `json:"monitor"`
	LastChecks []uptime.Heartbeat `json:"lastChecks"`
	LogTail    []string           `json:"logTail,omitempty"`
	Untrusted  []string           `json:"untrusted"`
	Links      map[string]string  `json:"links"`
}

type Monitor struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Target string `json:"target"`
}

type Logs struct {
	Container string `json:"container,omitempty"`
	Lines     []Line `json:"lines"`
	Untrusted bool   `json:"untrusted"`
}

type Line struct {
	T      *int64 `json:"t,omitempty"`
	Stream string `json:"stream,omitempty"`
	Line   string `json:"line"`
}

// Untrusted is the detail's field of that name.
var Untrusted = []string{"logTail", "lastChecks[].message", "summary", "service.name", "monitor.name", "monitor.target", "diagnoses"}

// LogOf is a log with these lines.
func LogOf(container string, lines []string) Logs {
	out := Logs{Container: container, Lines: []Line{}, Untrusted: true}
	for _, l := range lines {
		out.Lines = append(out.Lines, Line{Line: l})
	}
	return out
}

// Decode reads raw into v, a pointer to a type of the API. A field the API
// doesn't have is an error, and so is leaving out a date it always gives.
// Lists and maps left out are empty.
func Decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	return fill(reflect.ValueOf(v).Elem())
}

// Encode is v as the API writes it.
func Encode(v any) (json.RawMessage, error) {
	p := reflect.New(reflect.TypeOf(v))
	p.Elem().Set(reflect.ValueOf(v))
	if err := fill(p.Elem()); err != nil {
		return nil, err
	}
	return json.Marshal(p.Interface())
}

func fill(v reflect.Value) error {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			return fill(v.Elem())
		}
	case reflect.Map:
		if v.IsNil() && v.CanSet() {
			v.Set(reflect.MakeMap(v.Type()))
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			return nil
		}
		if v.IsNil() && v.CanSet() {
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		}
		for i := range v.Len() {
			if err := fill(v.Index(i)); err != nil {
				return err
			}
		}
	case reflect.Struct:
		if at, ok := v.Interface().(time.Time); ok {
			if at.IsZero() {
				return fmt.Errorf("a date is missing")
			}
			return nil
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if tag := f.Tag.Get("json"); !f.IsExported() || tag == "-" || strings.HasSuffix(tag, ",omitempty") {
				continue
			}
			if err := fill(v.Field(i)); err != nil {
				return fmt.Errorf("%s.%s: %w", v.Type().Name(), f.Name, err)
			}
		}
	}
	return nil
}
