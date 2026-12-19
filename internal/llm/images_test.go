package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

var png = Image{Mime: "image/png", Data: []byte("\x89PNG fake")}

var pngB64 = base64.StdEncoding.EncodeToString(png.Data)

const oaDone = `data: {"choices":[{"delta":{"content":"Bien."}}]}`

var anDone = []string{
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"Bien.\"}}",
	"event: message_stop\ndata: {\"type\":\"message_stop\"}",
}

// Without images a user message is a plain string (some local servers take
// nothing else); with them, an array of parts with data: URLs.
func TestOpenAIImages(t *testing.T) {
	var content []any
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		content = append(content, body["messages"].([]any)[1].(map[string]any)["content"])
	}, oaDone, `data: [DONE]`)
	p := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL, Model: "m"})
	if _, _, err := Complete(context.Background(), p, "s", "look", 10); err != nil {
		t.Fatal(err)
	}
	if out, _, err := CompleteImages(context.Background(), p, "s", "look", []Image{png, png}, 10); err != nil || out != "Bien." {
		t.Fatal(out, err)
	}
	if content[0] != "look" {
		t.Fatalf("no images: %#v", content[0])
	}
	parts := content[1].([]any)
	if len(parts) != 3 {
		t.Fatalf("parts %v", parts)
	}
	img := parts[0].(map[string]any)
	if img["type"] != "image_url" || img["image_url"].(map[string]any)["url"] != "data:image/png;base64,"+pngB64 {
		t.Fatalf("image %v", img)
	}
	if txt := parts[2].(map[string]any); txt["type"] != "text" || txt["text"] != "look" {
		t.Fatalf("text %v", txt)
	}
}

func TestAnthropicImages(t *testing.T) {
	var content [][]any
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		content = append(content, body["messages"].([]any)[0].(map[string]any)["content"].([]any))
	}, anDone...)
	p := mustNew(t, Conn{Provider: Anthropic, BaseURL: srv.URL, Model: "m", Key: "k"})
	if _, _, err := Complete(context.Background(), p, "s", "look", 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CompleteImages(context.Background(), p, "s", "look", []Image{png}, 10); err != nil {
		t.Fatal(err)
	}
	if len(content[0]) != 1 || content[0][0].(map[string]any)["type"] != "text" {
		t.Fatalf("no images: %v", content[0])
	}
	if len(content[1]) != 2 {
		t.Fatalf("blocks %v", content[1])
	}
	src := content[1][0].(map[string]any)["source"].(map[string]any)
	if content[1][0].(map[string]any)["type"] != "image" || src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != pngB64 {
		t.Fatalf("image %v", content[1][0])
	}
	if b := content[1][1].(map[string]any); b["type"] != "text" || b["text"] != "look" {
		t.Fatalf("text %v", b)
	}
}

// Only a refusal that names images, of a request that had them, is
// ErrNoImages.
func TestErrNoImages(t *testing.T) {
	cases := []struct {
		status int
		body   string
		images bool
		want   bool
	}{
		{400, `{"error":{"message":"image input is not supported - hint: you may need to provide the mmproj"}}`, true, true},
		{400, `{"error":{"message":"Invalid content type. image_url is only supported by certain models."}}`, true, true},
		{400, `{"object":"error","message":"qwen3 is not a multimodal model"}`, true, true},
		{404, `{"error":{"message":"No endpoints found that support image input"}}`, true, true},
		{400, `{"error":"model does not support vision"}`, true, true},
		{400, `{"error":"image input is not supported"}`, false, false}, // no images sent
		{400, `{"error":"max_tokens is too large"}`, true, false},
		{400, `{"error":"this image is too large"}`, true, false},
		{401, `{"error":"vision not supported for this key"}`, true, false},
		{429, `{"error":"image quota unsupported"}`, true, false},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, c.body, c.status)
		}))
		var imgs []Image
		if c.images {
			imgs = []Image{png}
		}
		for _, prov := range []string{OpenAI, Anthropic} {
			_, _, err := CompleteImages(context.Background(), mustNew(t, Conn{Provider: prov, BaseURL: srv.URL, Model: "m", Key: "k"}), "s", "u", imgs, 10)
			if err == nil || errors.Is(err, ErrNoImages) != c.want {
				t.Errorf("%s %d %s images=%v: %v", prov, c.status, c.body, c.images, err)
			}
		}
		srv.Close()
	}
}

// With images the prompt goes as a stream-json user message, images first;
// the CLI still gets no tool.
func TestClaudeCodeImages(t *testing.T) {
	d := fakeClaude(t)
	writeFile(t, filepath.Join(d, "out"), claudeOut("Se ve bien."))
	out, _, err := CompleteImages(context.Background(), claudeProvider("tok", nil), "s", "look", []Image{png}, 10)
	if err != nil || out != "Se ve bien." {
		t.Fatal(out, err)
	}
	args := readFile(t, filepath.Join(d, "args.1"))
	if !strings.Contains(args, "--input-format\nstream-json\n") || !strings.Contains(args, "--tools\n\n") {
		t.Fatalf("args %q", args)
	}
	var in struct {
		Type    string
		Message struct {
			Role    string
			Content []struct {
				Type, Text string
				Source     struct {
					Type      string
					MediaType string `json:"media_type"`
					Data      string
				}
			}
		}
	}
	stdin := readFile(t, filepath.Join(d, "stdin.1"))
	if err := json.Unmarshal([]byte(stdin), &in); err != nil || !strings.HasSuffix(stdin, "}\n") {
		t.Fatalf("stdin %q: %v", stdin, err)
	}
	c := in.Message.Content
	if in.Type != "user" || in.Message.Role != "user" || len(c) != 2 || c[0].Type != "image" || c[0].Source.Type != "base64" ||
		c[0].Source.MediaType != "image/png" || c[0].Source.Data != pngB64 || c[1].Type != "text" || c[1].Text != "look" {
		t.Fatalf("input %+v", in)
	}
}

const denied = `{"type":"result","subtype":"success","is_error":false,"result":"","permission_denials":[{"tool_name":"Bash","tool_use_id":"t1","tool_input":{"command":"cd /srv && ls | head"}},{"tool_name":"Read","tool_use_id":"t2","tool_input":{"file_path":"/etc/shadow"}}]}` + "\n"

// A run that ended with refused steps and no answer goes once more.
func TestClaudeCodeDenials(t *testing.T) {
	ctx := context.Background()
	req := Request{System: "s", Messages: []Msg{{Role: "user", Text: "x"}}}
	t.Run("second run answers", func(t *testing.T) {
		d := fakeClaude(t)
		writeFile(t, filepath.Join(d, "out.1"), denied)
		writeFile(t, filepath.Join(d, "out.2"), claudeOut("Hecho."))
		m, err := claudeProvider("tok", nil).Stream(ctx, req, nil)
		if err != nil || m.Text != "Hecho." || readFile(t, filepath.Join(d, "n")) != "2\n" {
			t.Fatal(m, err)
		}
		if readFile(t, filepath.Join(d, "stdin.2")) != "x" {
			t.Fatal("the retry changed the input")
		}
	})
	t.Run("denied twice", func(t *testing.T) {
		d := fakeClaude(t)
		writeFile(t, filepath.Join(d, "out"), denied)
		_, err := claudeProvider("tok", nil).Stream(ctx, req, nil)
		if err == nil || !strings.Contains(err.Error(), "Bash (cd /srv && ls | head), Read (/etc/shadow)") || readFile(t, filepath.Join(d, "n")) != "2\n" {
			t.Fatal(err)
		}
	})
	t.Run("error result with denials", func(t *testing.T) {
		d := fakeClaude(t)
		writeFile(t, filepath.Join(d, "out"), strings.Replace(denied, `"subtype":"success","is_error":false`, `"subtype":"error_max_turns","is_error":true`, 1))
		if _, err := claudeProvider("tok", nil).Stream(ctx, req, nil); err == nil || !strings.Contains(err.Error(), "refused Bash") || readFile(t, filepath.Join(d, "n")) != "2\n" {
			t.Fatal(err)
		}
	})
	t.Run("an answer despite denials", func(t *testing.T) {
		d := fakeClaude(t)
		writeFile(t, filepath.Join(d, "out"), strings.Replace(denied, `"result":""`, `"result":"Todo en orden."`, 1))
		m, err := claudeProvider("tok", nil).Stream(ctx, req, nil)
		if err != nil || m.Text != "Todo en orden." || readFile(t, filepath.Join(d, "n")) != "1\n" {
			t.Fatal(m, err)
		}
	})
}
