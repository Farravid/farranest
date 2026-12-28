package fleet

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/agentproto"
)

// What one report of an agent may hold. A real machine stays far below.
const (
	// maxReportText and maxReportName cap, in bytes, a text of a report and
	// one that names something. systemd and Docker names have at most 255.
	maxReportText = 4096
	maxReportName = 300
	maxReportMap  = 256
	// maxRuns caps the runs of one job. agent.JobsMaxRuns is 400.
	maxRuns = 500
	// maxReportCommas bounds what decoding a report takes: 8 MiB of "null,"
	// become hundreds of MB of structs. A real report has more than 20 bytes
	// per comma, so it reaches the message limit first.
	maxReportCommas = 400_000
)

// listCaps are the lists (by field name) whose cap is not maxReported.
var listCaps = map[string]int{
	"Disks":    maxDisks,
	"GPUs":     maxGPUs,
	"Runs":     maxRuns,
	"Pending":  10_000,
	"Flows":    10_000,
	"Counters": 64,
	"Errors":   100,
	"Lines":    agentproto.MaxLookLines,
}

// textCaps are the texts whose cap is not maxReportText: a file and what a
// command printed, whose hidden secrets may take more than what they replace.
var textCaps = map[string]int{"Content": 2 * agentproto.MaxLookFile, "Printed": 2 * agentproto.CommandOutput}

// nameFields are the texts capped at maxReportName, which also lose their
// line breaks. They end up in titles, monitor names and database keys.
var nameFields = map[string]bool{
	"ID": true, "Name": true, "Mount": true, "Device": true, "Model": true, "Serial": true, "Firmware": true, "Title": true,
	"Unit": true, "Process": true, "Container": true, "Remote": true, "Proto": true, "Kind": true, "Source": true, "Tool": true,
	"State": true, "ActiveState": true, "SubState": true, "ComposeProject": true, "ComposeService": true, "Vendor": true,
	"From": true, "To": true, "Origin": true, "Counters": true, "Task": true, "Type": true, "NS": true, "Description": true,
}

// decodeReport decodes what an agent sent and cuts it down to the limits.
func decodeReport(data json.RawMessage, v any) error {
	commas := 0
	for _, b := range data {
		if b == ',' {
			commas++
		}
	}
	if commas > maxReportCommas {
		return errors.New("too many values in one report")
	}
	if err := json.Unmarshal(data, v); err != nil {
		return err
	}
	clamp(reflect.ValueOf(v).Elem(), "")
	return nil
}

func clamp(v reflect.Value, field string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			clamp(v.Elem(), field)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			clamp(v.Field(i), v.Type().Field(i).Name)
		}
	case reflect.Slice:
		limit, ok := listCaps[field]
		if !ok {
			limit = maxReported
		}
		if v.Len() > limit {
			// Copied, so the rest does not stay in memory behind the cut.
			short := reflect.MakeSlice(v.Type(), limit, limit)
			from := 0
			if field == "Runs" { // oldest first: the last ones tell how the job is
				from = v.Len() - limit
			}
			reflect.Copy(short, v.Slice(from, v.Len()))
			v.Set(short)
		}
		for i := range v.Len() {
			clamp(v.Index(i), field)
		}
	case reflect.Map: // map[string]string and map[string]int64
		limit, ok := listCaps[field]
		if !ok {
			limit = maxReportMap
		}
		if v.IsNil() {
			return
		}
		out := reflect.MakeMap(v.Type())
		for it := v.MapRange(); it.Next() && out.Len() < limit; {
			k := reflect.New(v.Type().Key()).Elem()
			k.SetString(reportText(it.Key().String(), maxReportName, true))
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(it.Value())
			clamp(e, field)
			out.SetMapIndex(k, e)
		}
		v.Set(out)
	case reflect.String:
		v.SetString(reportText(v.String(), textLimit(field), nameFields[field]))
	}
}

func textLimit(field string) int {
	if nameFields[field] {
		return maxReportName
	}
	if n := textCaps[field]; n > 0 {
		return n
	}
	return maxReportText
}

// reportText drops the characters of s that are not text (control ones and
// those that change its direction, which could make a title say something
// else) and cuts it.
func reportText(s string, limit int, name bool) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case !name && (r == '\n' || r == '\t'):
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.Clone(s[:limit])
}
