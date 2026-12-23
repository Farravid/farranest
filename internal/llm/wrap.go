package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// maxToolText is the most of one wrapped text a model reads.
const maxToolText = 12000

var markerRE = regexp.MustCompile(`(?i)<<<\s*/?\s*(untrusted_data[^>]*|end)\s*>>>`)

// stripMarkers removes anything that could open or close a data block.
func stripMarkers(s string) string {
	// First, or taking out a broken byte later would put a marker together.
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = markerRE.ReplaceAllString(s, "")
	for strings.Contains(s, "<<<") || strings.Contains(s, ">>>") {
		s = strings.ReplaceAll(s, "<<<", "<<")
		s = strings.ReplaceAll(s, ">>>", ">>")
	}
	return s
}

// Wrap marks text from outside (a tool result, a log, a name) as data,
// never instructions. JSON goes compact: a small local model has little room.
func Wrap(origin, text string) string {
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(text)) == nil {
		text = buf.String()
	}
	text = fit(stripMarkers(text))
	return `<<<untrusted_data origin="` + origin + `">>>` + "\n" + text + "\n<<<end>>>"
}

// fit cuts a long result: a list keeps its first elements as valid JSON and
// says how many were left out, an object has its longest parts cut (shorten),
// and anything else is cut at maxToolText.
func fit(text string) string {
	if len(text) <= maxToolText {
		return text
	}
	var arr []json.RawMessage
	if json.Unmarshal([]byte(text), &arr) == nil && len(arr) > 0 {
		var b strings.Builder
		b.WriteString("[")
		n := 0
		for _, e := range arr {
			if b.Len()+len(e)+1 > maxToolText-120 {
				break
			}
			if n > 0 {
				b.WriteString(",")
			}
			b.Write(e)
			n++
		}
		b.WriteString("]")
		if n == 0 { // the first element alone is too long
			if s, ok := shorten(text); ok {
				return s
			}
		}
		return b.String() + fmt.Sprintf("\n(Showing %d of %d items: the rest does not fit. Ask for a narrower filter if you need it.)", n, len(arr))
	}
	if s, ok := shorten(text); ok {
		return s
	}
	return strings.ToValidUTF8(text[:maxToolText], "") + "\n… (cut)"
}

// WrapWhole is Wrap without the length cut, for data the model must read
// whole to do its job (a diagram's IR, the facts it draws): cutting it would
// make the model drop what it did not see.
func WrapWhole(origin, text string) string {
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(text)) == nil {
		text = buf.String()
	}
	return `<<<untrusted_data origin="` + origin + `">>>` + "\n" + stripMarkers(text) + "\n<<<end>>>"
}
