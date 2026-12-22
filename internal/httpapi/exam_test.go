package httpapi

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/exam/api"
)

func jsonFields(t reflect.Type, into map[string]bool) map[string]bool {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && name == "":
			jsonFields(f.Type, into)
		case name != "" && name != "-":
			into[name] = true
		}
	}
	return into
}

// TestExamShapes: what the agents read in the exams has this package's fields.
func TestExamShapes(t *testing.T) {
	detail := jsonFields(reflect.TypeFor[incidentView](), jsonFields(reflect.TypeFor[alertDetail](), map[string]bool{"untrusted": true, "links": true})) // incidentGet
	if !slices.Equal(api.Untrusted, untrustedFields) {
		t.Error("untrusted fields differ")
	}
	for name, x := range map[string]struct {
		exam reflect.Type
		want map[string]bool
	}{
		"service":  {reflect.TypeFor[api.Service](), jsonFields(reflect.TypeFor[serviceView](), map[string]bool{})},
		"incident": {reflect.TypeFor[api.Incident](), jsonFields(reflect.TypeFor[incidentView](), map[string]bool{})},
		"detail":   {reflect.TypeFor[api.IncidentDetail](), detail},
		"log line": {reflect.TypeFor[api.Line](), jsonFields(reflect.TypeFor[logLine](), map[string]bool{})},
	} {
		if got := jsonFields(x.exam, map[string]bool{}); !maps.Equal(got, x.want) {
			t.Errorf("%s: %v, want %v", name, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(x.want)))
		}
	}
}
