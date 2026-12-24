package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/farravid/farranest/internal/llm"
)

// The ways open models write a call when their server does not read it.
var callFormats = map[string]string{
	"hermes":                 "<tool_call>\n{\"name\":\"restart\",\"arguments\":{\"target\":\"a\"}}\n</tool_call>",
	"qwen coder":             "<tool_call>\n<function=restart>\n<parameter=target>\na\n</parameter>\n</function>\n</tool_call>",
	"qwen coder, no tag":     "<function=restart>\n<parameter=target>\na\n</parameter>\n</function>",
	"llama <function=>{}":    "<function=restart>{\"target\":\"a\"}</function>",
	"prose, own line":        "I will restart it.\n\n<tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>",
	"prose, same line":       "I will restart it. <tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>",
	"prose, same line, qwen": "I will restart it: <function=restart>\n</function>",
	"after </think>":         "</think><tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>",
	"cut in the name":        "<tool_call>\n{\"name\":\"rest",
	"cut in the arguments":   "<tool_call>\n{\"name\":\"restart\",\"arguments\":{\"targ",
	"cut after the tag":      "<tool_call>",
	"cut qwen, no tag":       "<function=rest",
	"several":                "<tool_call>\n{\"name\":\"look\",\"arguments\":{}}\n</tool_call>\n<tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>",
	"bare JSON (llama 3)":    "{\"name\": \"restart\", \"parameters\": {\"target\": \"a\"}}",
	"python_tag (llama 3)":   "<|python_tag|>{\"name\": \"restart\", \"parameters\": {\"target\": \"a\"}}",
	"bare JSON, function":    "{\"type\":\"function\",\"function\":{\"name\":\"restart\",\"arguments\":{}}}",
	"JSON in a block":        "```json\n{\"name\": \"restart\", \"arguments\": {\"target\": \"a\"}}\n```",
	"tag in a block":         "```xml\n<tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>\n```",
	"mistral":                "[TOOL_CALLS][{\"name\": \"restart\", \"arguments\": {\"target\": \"a\"}}]",
	"mistral, new":           "[TOOL_CALLS]restart[ARGS]{\"target\": \"a\"}",
	"GLM":                    "<tool_call>restart\n<arg_key>target</arg_key>\n<arg_value>a</arg_value>\n</tool_call>",
	"gpt-oss":                "<|channel|>commentary to=functions.restart <|constrain|>json<|message|>{\"target\":\"a\"}",
	"invoke":                 "<function_calls>\n<invoke name=\"restart\">\n<parameter name=\"target\">a</parameter>\n</invoke>\n</function_calls>",
	"tools tag":              "<tools>\n{\"name\":\"restart\",\"arguments\":{}}\n</tools>",
}

// As an agent: only JSON with a summary is an answer. The model makes the call when
// it has the tools, and answers well when it has not.
func TestCallFormatsOfAnAgent(t *testing.T) {
	for name, text := range callFormats {
		ran := false
		h := &memory{do: func(c llm.ToolCall) llm.Msg { ran = ran || c.Name == "restart"; return llm.Msg{Text: "Noted"} }}
		s := &script{steps: []func(llm.Request) (llm.Msg, error){says(text), func(r llm.Request) (llm.Msg, error) {
			if r.Tools != nil {
				return calls("restart", `{"target":"a"}`)(r)
			}
			return says(`{"summary":"down"}`)(r)
		}, says(`{"summary":"down"}`)}}
		out, _, err := (&Loop{Provider: s, Host: h, Acts: func(n string) bool { return n != "look" }, Valid: func(a string) error {
			var v struct{ Summary string }
			if json.Unmarshal([]byte(a), &v) != nil || v.Summary == "" {
				return errors.New("the summary is missing")
			}
			return nil
		}}).Run(context.Background(), ask)
		if err != nil || !ran {
			t.Errorf("%s: %q %v, ran %v", name, out, err, ran)
		}
	}
}

// As the chat: any text is an answer.
func TestCallFormatsInTheChat(t *testing.T) {
	for name, text := range callFormats {
		_, out, err := run(t, Loop{Acts: func(n string) bool { return n != "look" }}, says(text), calls("restart", `{}`), says("done"))
		if err != nil || out != "done" {
			t.Errorf("%s: %q %v", name, out, err)
		}
	}
}

// Quoted, not called.
func TestCallsQuoted(t *testing.T) {
	for name, text := range map[string]string{
		"log line, unfenced": "The log says:\n<tool_call>\n{\"name\":\"get_weather\",\"arguments\":{}}\nso the parser is off. Start vllm with --tool-call-parser hermes.",
		"indented log":       "The log says:\n\n    <tool_call>{\"name\":\"get_weather\"}\n\nStart it with --jinja.",
		"quote":              "> <tool_call>{\"name\":\"get_weather\"}\n\nStart it with --jinja.",
		"inline code":        "It prints `<tool_call>{\"name\":\"x\"}` because of the template.",
		"tilde fence":        "~~~\n<tool_call>\n{\"name\":\"x\"}\n~~~\nStart it with --jinja.",
	} {
		s, out, err := run(t, Loop{Acts: func(n string) bool { return n != "look" }}, says(text))
		if err != nil || out != text || len(s.reqs) != 1 {
			t.Errorf("%-20s refused after %d requests: %v", name, len(s.reqs), err)
		}
	}
}

// A read written as text whose arguments have a "name": it is not taken for a change.
func TestReadWithANameArgument(t *testing.T) {
	acts := Loop{Acts: func(n string) bool { return n != "look" }}
	_, _, err := run(t, acts, says("<tool_call>\n{\"name\":\"look\",\"arguments\":{\"name\":\"jellyfin\"}}\n</tool_call>"), says("jellyfin is fine"))
	if err != nil {
		t.Errorf("only a read was written, and the good answer after it fails: %v", err)
	}
}

// The server reads one call and leaves the other in the text.
func TestOneReadOneWritten(t *testing.T) {
	h := &memory{}
	ran := false
	h.do = func(c llm.ToolCall) llm.Msg { ran = ran || c.Name == "restart"; return llm.Msg{Text: "x"} }
	_, out, err := run(t, Loop{Host: h, Acts: func(n string) bool { return n != "look" }}, func(llm.Request) (llm.Msg, error) {
		return llm.Msg{Role: "assistant", Text: "<tool_call>\n{\"name\":\"restart\",\"arguments\":{}}\n</tool_call>", Calls: []llm.ToolCall{{ID: "c", Name: "look", Args: json.RawMessage(`{}`)}}}, nil
	}, says("Done: restarted."))
	if !errors.Is(err, ErrNotRun) || ran {
		t.Errorf("%q %v and nothing was restarted", out, err)
	}
}

// Two changes written, one made.
func TestTwoWrittenOneMade(t *testing.T) {
	var ran []string
	h := &memory{do: func(c llm.ToolCall) llm.Msg { ran = append(ran, string(c.Args)); return llm.Msg{Text: "x"} }}
	_, out, err := run(t, Loop{Host: h, Acts: func(n string) bool { return n != "look" }},
		says("<tool_call>\n{\"name\":\"restart\",\"arguments\":{\"target\":\"a\"}}\n</tool_call>\n<tool_call>\n{\"name\":\"restart\",\"arguments\":{\"target\":\"b\"}}\n</tool_call>"),
		calls("restart", `{"target":"a"}`), says("Both restarted."))
	if !errors.Is(err, ErrNotRun) || len(ran) != 1 {
		t.Errorf("%q %v, ran %v", out, err, ran)
	}
}

// A read written as text early, put right, and again much later.
func TestWrittenReadTwiceInALongTurn(t *testing.T) {
	const written = "<tool_call>\n{\"name\":\"look\",\"arguments\":{}}\n</tool_call>"
	steps := []func(llm.Request) (llm.Msg, error){says(written)}
	for i := range 8 {
		steps = append(steps, calls("look", fmt.Sprintf(`{"n":%d}`, i)))
	}
	steps = append(steps, says(written), says("the disk"))
	_, _, err := run(t, Loop{Acts: func(n string) bool { return n != "look" }}, steps...)
	if err != nil {
		t.Errorf("eight good steps in between, only reads written, and the turn fails: %v", err)
	}
}

func wrapped(f func(c llm.ToolCall) string) *memory {
	return &memory{do: func(c llm.ToolCall) llm.Msg { return llm.Msg{Text: llm.Wrap(c.Name, f(c))} }}
}

// Waiting for a run the tool says to poll.
func TestPollARun(t *testing.T) {
	i := 0
	h := wrapped(func(llm.ToolCall) string {
		if i++; i < 5 {
			return `{"id":3,"runbookId":"restart","status":"running","startedAt":"2026-12-24T10:00:00Z","endedAt":null,"steps":[]}`
		}
		return `{"id":3,"runbookId":"restart","status":"succeeded","startedAt":"2026-12-24T10:00:00Z","endedAt":"2026-12-24T10:00:40Z","steps":[]}`
	})
	n := 0
	run(t, Loop{Host: h}, func(r llm.Request) (llm.Msg, error) {
		if r.Tools == nil || n == 6 {
			return says("end")(r)
		}
		n++
		return calls("get_runbook_run", `{"runId":3}`)(r)
	})
	if n != 6 {
		t.Errorf("asked %d times of 6", n)
	}
}

// The same call over and over, whose result moves by itself.
func TestSameCallForEver(t *testing.T) {
	for name, f := range map[string]func(i int) string{
		"CPU of a container": func(i int) string { return fmt.Sprintf(`[{"id":"1:app","state":"running","cpuPct":%d.%d}]`, i%7, i) },
		"a log with ids":     func(i int) string { return fmt.Sprintf(`{"lines":[{"line":"GET /health req=%08x"}]}`, i*7919) },
		"a log with ms":      func(i int) string { return fmt.Sprintf(`{"lines":[{"line":"GET /health 200 %dms"}]}`, i) },
		"a log, 12:00:01.": func(i int) string {
			return fmt.Sprintf(`{"lines":[{"line":"[%02d/Dec/2026:10:00:%02d +0100] GET / 200"}]}`, 24, i%60)
		},
	} {
		i, n := 0, 0
		h := wrapped(func(llm.ToolCall) string { i++; return f(i) })
		run(t, Loop{Host: h}, func(r llm.Request) (llm.Msg, error) {
			if r.Tools == nil || n == 50 {
				return says("end")(r)
			}
			n++
			return calls("look", `{}`)(r)
		})
		if n > anyCall {
			t.Errorf("%s: cut after %d of the same call", name, n)
		}
	}
}

// A call is noticed even if its tool can only be told by its name being there.
func TestCallOfNamedTool(t *testing.T) {
	for _, text := range []string{
		`<|tool_call>call:restart{target:<|"|>a<|"|>}<tool_call|>`,
		"<tool_call>\n{\"tool\":\"restart\",\"arguments\":{\"target\":\"a\"}}\n</tool_call>",
		"<function name=\"restart\">\n<parameter name=\"target\">a</parameter>\n</function>",
	} {
		if _, out, err := run(t, Loop{Acts: func(n string) bool { return n != "look" }}, says(text), says("Done: a has been restarted.")); !errors.Is(err, ErrNotRun) {
			t.Errorf("%s: %q %v", text, out, err)
		}
	}
}

// As mcp gives them, with their keys in order.
func TestUnderWay(t *testing.T) {
	for text, want := range map[string]bool{
		`{"id":3,"operation":{"by":"sam","id":"k","started":"2026-12-24T10:00:00Z","state":"running"}}`: true,
		`{"id":3,"operation":{"by":"sam","id":"k","started":"2026-12-24T10:00:00Z","state":"done"}}`:    false,
		`{"runs":[{"id":"k","result":"running","start":1766570000000}]}`:                                true,
		`[{"id":"1:app","startedAt":1766570000000,"state":"running"}]`:                                  false,
	} {
		if underWay(llm.Wrap("look", text)) != want {
			t.Errorf("%s", text)
		}
	}
}
