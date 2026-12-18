package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/farravid/farranest/internal/upd"
)

// NeedsPersonError means Farranest found the compose file but must not edit the
// line itself (a variable, a pinned digest, another image): a person does it.
type NeedsPersonError struct {
	Reason string
	// NoLine: the service has no image: line of its own in this file. In a
	// stack over several files that file doesn't set the image; another may.
	NoLine bool
}

func (e *NeedsPersonError) Error() string { return e.Reason }

// IsNeedsPerson reports whether err asks for a person instead of a commit.
func IsNeedsPerson(err error) bool {
	var n *NeedsPersonError
	return errors.As(err, &n)
}

// IsNoImageLine: err is a NeedsPersonError because the file has no image:
// line for the service (it may come from an anchor, extends or another file).
func IsNoImageLine(err error) bool {
	var n *NeedsPersonError
	return errors.As(err, &n) && n.NoLine
}

// line is one line of a file with its ending kept apart, so edits can be
// written back byte for byte.
type line struct {
	text string // without the line ending
	end  string // "\n", "\r\n" or "" (last line without ending)
}

func splitLines(b []byte) []line {
	var out []line
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			out = append(out, line{text: string(b)})
			break
		}
		t, end := string(b[:i]), "\n"
		if strings.HasSuffix(t, "\r") {
			t, end = t[:len(t)-1], "\r\n"
		}
		out = append(out, line{text: t, end: end})
		b = b[i+1:]
	}
	return out
}

func joinLines(ls []line) []byte {
	var b bytes.Buffer
	for _, l := range ls {
		b.WriteString(l.text)
		b.WriteString(l.end)
	}
	return b.Bytes()
}

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

// blank lines and comment-only lines don't open or close YAML blocks.
func skippable(s string) bool {
	t := strings.TrimSpace(s)
	return t == "" || strings.HasPrefix(t, "#")
}

// keyOf returns the mapping key of a block line ("image" for `image: x`,
// `"web":` → web), or "" when the line isn't a plain `key:` entry.
func keyOf(s string) (key, rest string) {
	t := strings.TrimLeft(s, " ")
	if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "{") {
		return "", ""
	}
	var k string
	switch {
	case strings.HasPrefix(t, `"`) || strings.HasPrefix(t, `'`):
		q := t[:1]
		j := strings.Index(t[1:], q)
		if j < 0 {
			return "", ""
		}
		k, t = t[1:1+j], t[2+j:]
		if !strings.HasPrefix(t, ":") {
			return "", ""
		}
		t = t[1:]
	default:
		i := strings.Index(t, ":")
		if i <= 0 || (i+1 < len(t) && t[i+1] != ' ' && t[i+1] != '\t') {
			return "", ""
		}
		k, t = t[:i], t[i+1:]
	}
	return k, t
}

// imageLine is where the value of `image:` sits inside its line.
type imageLine struct {
	idx        int    // 0-based line index
	start, end int    // byte offsets of the value inside the line text (quotes excluded)
	value      string // the image reference as written
}

// findImage locates services.<service>.image. It never reserialises the YAML:
// it walks indentation the way a person reads the file.
func findImage(ls []line, service string) (*imageLine, error) {
	services := -1
	for i, l := range ls {
		if skippable(l.text) || indentOf(l.text) != 0 {
			continue
		}
		if k, rest := keyOf(l.text); k == "services" && strings.TrimSpace(stripComment(rest)) == "" {
			services = i
			break
		}
	}
	if services < 0 {
		return nil, fmt.Errorf("the compose file has no services section")
	}
	childIndent, svcLine := -1, -1
	for i := services + 1; i < len(ls); i++ {
		t := ls[i].text
		if skippable(t) {
			continue
		}
		ind := indentOf(t)
		if ind == 0 {
			break // next top-level key
		}
		if childIndent < 0 {
			childIndent = ind
		}
		if ind != childIndent {
			continue
		}
		if k, _ := keyOf(t); k == service {
			svcLine = i
			break
		}
	}
	if svcLine < 0 {
		return nil, fmt.Errorf("service %q is not in this compose file", service)
	}
	propIndent := -1
	for i := svcLine + 1; i < len(ls); i++ {
		t := ls[i].text
		if skippable(t) {
			continue
		}
		ind := indentOf(t)
		if ind <= childIndent {
			break // next service or top-level key
		}
		if propIndent < 0 {
			propIndent = ind
		}
		if ind != propIndent {
			continue
		}
		k, rest := keyOf(t)
		if k != "image" {
			continue
		}
		return parseValue(i, t, rest)
	}
	return nil, &NeedsPersonError{Reason: fmt.Sprintf("service %q has no image: line of its own (does it come from an anchor or extends?)", service), NoLine: true}
}

func stripComment(s string) string {
	if i := strings.Index(s, " #"); i >= 0 {
		return s[:i]
	}
	if strings.HasPrefix(strings.TrimSpace(s), "#") {
		return ""
	}
	return s
}

// parseValue finds the value bytes of `image: <value>` inside line text t;
// rest is what follows the colon.
func parseValue(idx int, t, rest string) (*imageLine, error) {
	off := len(t) - len(rest)
	trimmed := strings.TrimLeft(rest, " \t")
	off += len(rest) - len(trimmed)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return nil, &NeedsPersonError{Reason: "the image: line is empty"}
	}
	if q := trimmed[0]; q == '"' || q == '\'' {
		j := strings.IndexByte(trimmed[1:], q)
		if j < 0 {
			return nil, fmt.Errorf("unclosed quote in the image: line")
		}
		return &imageLine{idx: idx, start: off + 1, end: off + 1 + j, value: trimmed[1 : 1+j]}, nil
	}
	v := stripComment(trimmed)
	v = strings.TrimRight(v, " \t")
	return &imageLine{idx: idx, start: off, end: off + len(v), value: v}, nil
}

// checkWritten refuses lines Farranest must not touch and returns the written
// image name (as the person wrote it, without tag or digest).
func checkWritten(value string, want upd.ImageRef) (string, error) {
	if strings.Contains(value, "${") || strings.Contains(value, "$") {
		return "", &NeedsPersonError{Reason: fmt.Sprintf("the image uses a variable (%s): change it in the .env file", value)}
	}
	got, err := upd.ParseImageRef(value)
	if err != nil {
		return "", &NeedsPersonError{Reason: err.Error()}
	}
	if got.Digest != "" {
		return "", &NeedsPersonError{Reason: fmt.Sprintf("%s is pinned by digest by hand: Farranest does not touch it", value)}
	}
	if got.Name() != want.Name() {
		return "", &NeedsPersonError{Reason: fmt.Sprintf("the compose file says %s, but the container runs %s", got.Name(), want.Name())}
	}
	if got.Tag != want.Tag {
		return "", fmt.Errorf("the line no longer says %s but %s: someone changed it", want.String(), value)
	}
	name := value
	if i := strings.LastIndex(name, ":"); i >= 0 && !strings.Contains(name[i:], "/") {
		name = name[:i]
	}
	return name, nil
}

// ImageLine finds services.<service>.image in content and checks Farranest may
// change it for a container running image. It returns the 1-based line; a
// NeedsPersonError (with the line, when found) means Farranest must not edit it.
func ImageLine(content []byte, service, image string) (int, error) {
	running, err := upd.ParseImageRef(image)
	if err != nil {
		return 0, err
	}
	il, err := findImage(splitLines(content), service)
	if err != nil {
		return 0, err
	}
	if _, err := checkWritten(il.value, running); err != nil {
		if !IsNeedsPerson(err) {
			// The line says another version: the file is there and a person
			// decides which one is right (Locate does the same).
			err = &NeedsPersonError{Reason: err.Error()}
		}
		return 0, err
	}
	return il.idx + 1, nil
}

// EditImageLine changes services.<service>.image from `from` to `to` and
// returns the new content and the 1-based line. Only the tag characters of
// that line change; everything else stays byte for byte (comments, quotes,
// CRLF, anchors). It refuses variables, digests pinned by hand, another image
// name and a line that no longer says `from`.
func EditImageLine(content []byte, service string, from, to upd.ImageRef) ([]byte, int, error) {
	ls := splitLines(content)
	il, err := findImage(ls, service)
	if err != nil {
		return nil, 0, err
	}
	name, err := checkWritten(il.value, from)
	if err != nil {
		return nil, il.idx + 1, err
	}
	if to.Name() != from.Name() || to.Tag == "" {
		return nil, il.idx + 1, fmt.Errorf("only the tag of the same image can change")
	}
	nv := name + ":" + to.Tag
	if to.Digest != "" {
		nv += "@" + to.Digest
	}
	t := ls[il.idx].text
	ls[il.idx].text = t[:il.start] + nv + t[il.end:]
	return joinLines(ls), il.idx + 1, nil
}
