package notify

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"strings"
	"text/template"
	"text/template/parse"
	"unicode"
	"unicode/utf8"
)

// TemplateData is what a message template sees. Monitor and Message come from
// outside (names, logs, check output): they arrive cleaned of control and
// direction characters, and md/html escape them further for channels that
// format text.
type TemplateData struct {
	Title    string // the default title, translated
	Message  string // the default body, translated
	Monitor  string // name of the monitor, "" for notices not about one
	Status   string // monitor status: up, degraded, down, maintenance...
	Severity string // info, warning, critical
	Kind     string // down, degraded, recovered, approval, update.failed...
	URL      string // link to the monitor or approval in the web
}

const (
	maxTemplate = 2000 // characters of a template
	maxTitle    = 250  // characters of a rendered title
	maxBody     = 4000 // characters of a rendered body
)

// templateFuncs are the only functions a template may call, besides the
// comparisons and logic of text/template listed in allowedBuiltins.
var templateFuncs = template.FuncMap{
	"upper": limited(strings.ToUpper),
	"lower": limited(strings.ToLower),
	"trunc": func(n int, s string) string {
		if n < 0 {
			n = 0
		}
		if utf8.RuneCountInString(s) <= n {
			return s
		}
		return string([]rune(s)[:n]) + "…"
	},
	"default": func(def, s string) string {
		if strings.TrimSpace(s) == "" {
			return def
		}
		return s
	},
	"md":   limited(escapeMarkdown),
	"html": limited(html.EscapeString),
}

// limited refuses input longer than 4×maxBody: md and html grow the text,
// so chaining them would otherwise double it at every step.
func limited(f func(string) string) func(string) (string, error) {
	return func(s string) (string, error) {
		if len(s) > 4*maxBody {
			return "", errInputTooLong
		}
		return f(s), nil
	}
}

var allowedBuiltins = map[string]bool{"and": true, "or": true, "not": true, "eq": true, "ne": true, "lt": true, "le": true, "gt": true, "ge": true, "len": true}

// ParseTemplate checks a message template: text/template with fields,
// if/else/with and the functions above. range, define, template, variables,
// printf and call are refused, so a template cannot loop or build huge text.
func ParseTemplate(src string) (*template.Template, error) {
	if utf8.RuneCountInString(src) > maxTemplate {
		return nil, fmt.Errorf("the template is longer than %d characters", maxTemplate)
	}
	t, err := template.New("msg").Option("missingkey=error").Funcs(templateFuncs).Parse(src)
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "template: msg:"))
	}
	if t.Tree != nil {
		if err := checkNode(t.Tree.Root); err != nil {
			return nil, err
		}
	}
	if len(t.Templates()) > 1 {
		return nil, errors.New("define and block are not allowed")
	}
	return t, nil
}

func checkNode(n parse.Node) error {
	switch n := n.(type) {
	case nil, *parse.TextNode, *parse.DotNode, *parse.StringNode, *parse.NumberNode, *parse.BoolNode, *parse.NilNode, *parse.FieldNode:
		return nil
	case *parse.ListNode:
		if n == nil {
			return nil
		}
		for _, c := range n.Nodes {
			if err := checkNode(c); err != nil {
				return err
			}
		}
		return nil
	case *parse.ActionNode:
		return checkNode(n.Pipe)
	case *parse.PipeNode:
		if n == nil {
			return nil
		}
		if len(n.Decl) > 0 {
			return errors.New("variables are not allowed")
		}
		for _, c := range n.Cmds {
			if err := checkNode(c); err != nil {
				return err
			}
		}
		return nil
	case *parse.CommandNode:
		for _, a := range n.Args {
			if err := checkNode(a); err != nil {
				return err
			}
		}
		return nil
	case *parse.IdentifierNode:
		if _, ok := templateFuncs[n.Ident]; ok || allowedBuiltins[n.Ident] {
			return nil
		}
		return fmt.Errorf("the function %q is not allowed", n.Ident)
	case *parse.IfNode:
		return checkBranch(&n.BranchNode)
	case *parse.WithNode:
		return checkBranch(&n.BranchNode)
	case *parse.CommentNode:
		return nil
	}
	return fmt.Errorf("%s is not allowed", nodeName(n))
}

func checkBranch(b *parse.BranchNode) error {
	for _, n := range []parse.Node{b.Pipe, b.List, b.ElseList} {
		if err := checkNode(n); err != nil {
			return err
		}
	}
	return nil
}

func nodeName(n parse.Node) string {
	switch n.(type) {
	case *parse.RangeNode:
		return "range"
	case *parse.TemplateNode:
		return "template"
	case *parse.VariableNode:
		return "a variable"
	case *parse.BreakNode, *parse.ContinueNode:
		return "break and continue"
	}
	return "that construct"
}

// capped stops a template once it has written more than max bytes.
type capped struct {
	bytes.Buffer
	max int
}

var (
	errTooLong      = errors.New("too long")
	errInputTooLong = fmt.Errorf("a function got more than %d bytes", 4*maxBody)
)

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.Len(); len(p) > room {
		c.Buffer.Write(p[:max(room, 0)])
		return max(room, 0), errTooLong
	}
	return c.Buffer.Write(p)
}

// Render runs src over data. It returns the text cut to max characters.
func Render(src string, data TemplateData, max int) (string, error) {
	t, err := ParseTemplate(src)
	if err != nil {
		return "", err
	}
	data.Monitor, data.Message = clean(data.Monitor, false), clean(data.Message, true)
	data.Title = clean(data.Title, false)
	out := &capped{max: 4 * max}
	if err := t.Execute(out, data); err != nil && !errors.Is(err, errTooLong) {
		return "", errors.New(strings.TrimPrefix(err.Error(), "template: msg:"))
	}
	// The cap can cut a character in half.
	s := strings.TrimSpace(strings.ToValidUTF8(out.String(), ""))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max-1]) + "…"
	}
	return s, nil
}

// clean drops control and bidi characters from outside text, so a container
// name cannot fake a new line or reverse what follows it.
func clean(s string, keepNewlines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && keepNewlines, r == '\t':
			return r
		case r == '\n', r == '\r', r == 0x2028, r == 0x2029: // line and paragraph separators break lines too
			return ' '
		case unicode.IsControl(r), r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F, r == 0x061C:
			return -1
		}
		return r
	}, s)
}

// escapeMarkdown backslash-escapes every character Telegram's MarkdownV2
// reserves (a superset of what Discord, Slack and Matrix use), and breaks
// @mentions.
func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\_*[]()~`>#+-=|{}.!", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		if r == '@' {
			b.WriteRune('\u200b')
		}
	}
	return b.String()
}

// Templates are the title and body templates of one channel; "" keeps the
// default.
type Templates struct{ Title, Body string }

// apply renders n's title and message with tpl. A template that fails at send
// time or comes out empty (services refuse an empty message) falls back to the
// default text, so a notice is never lost to it.
func (tpl Templates) apply(n Notification) (Notification, error) {
	data := n.templateData()
	var errs []error
	if tpl.Title != "" {
		if s, err := Render(tpl.Title, data, maxTitle); err != nil {
			errs = append(errs, err)
		} else if strings.TrimSpace(s) != "" {
			n.Title = s
		}
	}
	if tpl.Body != "" {
		if s, err := Render(tpl.Body, data, maxBody); err != nil {
			errs = append(errs, err)
		} else if strings.TrimSpace(s) != "" {
			n.Message, n.bodyTemplated = s, true
		}
	}
	return n, errors.Join(errs...)
}

func (n Notification) templateData() TemplateData {
	return TemplateData{Title: n.Title, Message: n.Message, Monitor: n.Monitor, Status: n.Status, Severity: string(n.Severity), Kind: n.Kind, URL: n.Click}
}

// Preview renders tpl over n as a channel would send it; withLink adds the
// link to a default body the way shoutrrr does. Unlike sending, a broken
// template is an error.
func Preview(tpl Templates, n Notification, withLink bool) (Notification, error) {
	out, err := tpl.apply(n)
	if err != nil {
		return out, err
	}
	if withLink && !out.bodyTemplated && out.Click != "" {
		out.Message += "\n" + out.Click
	}
	return out, nil
}
