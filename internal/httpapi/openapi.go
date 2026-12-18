package httpapi

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

//go:embed openapi/components.json
var componentsJSON []byte

var pathParam = regexp.MustCompile(`\{([a-zA-Z]+)\}`)

func schemaRef(name string) map[string]any {
	if strings.HasPrefix(name, "[]") {
		return map[string]any{"type": "array", "items": schemaRef(name[2:])}
	}
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

// OpenAPI builds the OpenAPI 3.1 document from the mounted routes.
func (s *Server) OpenAPI() map[string]any {
	s.Handler()
	var schemas map[string]any
	json.Unmarshal(componentsJSON, &schemas)
	paths := map[string]any{}
	tags := []map[string]string{}
	seenTag := map[string]bool{}
	errResp := func(desc string) map[string]any {
		return map[string]any{"description": desc, "content": map[string]any{"application/json": map[string]any{"schema": schemaRef("Error")}}}
	}
	for _, rt := range s.mounted {
		if !seenTag[rt.Tag] {
			seenTag[rt.Tag] = true
			tags = append(tags, map[string]string{"name": rt.Tag})
		}
		p := rt.Path
		item, _ := paths[p].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[p] = item
		}
		op := map[string]any{"operationId": rt.OperationID, "summary": rt.Summary, "tags": []string{rt.Tag}}
		var params []map[string]any
		for _, m := range pathParam.FindAllStringSubmatch(p, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
		}
		responses := map[string]any{}
		ok := map[string]any{"description": "Correcto"}
		switch {
		case rt.ContentType != "":
			ok["content"] = map[string]any{rt.ContentType: map[string]any{"schema": map[string]string{"type": "string"}}}
		case rt.Response != "":
			ok["content"] = map[string]any{"application/json": map[string]any{"schema": schemaRef(rt.Response)}}
		}
		responses["200"] = ok
		if rt.Public {
			op["security"] = []any{}
		} else {
			if rt.PersonOnly {
				op["security"] = []any{map[string]any{"cookieAuth": []string{}}}
			} else {
				op["security"] = []any{map[string]any{"bearerAuth": []string{}}, map[string]any{"cookieAuth": []string{}}}
			}
			op["x-farranest-scopes"] = nonNilScopes(rt.Scopes)
			responses["401"] = errResp("No session or valid key")
			responses["403"] = errResp("A permission is missing (required field) or the CSRF token")
			if mutatingMethod(rt.Method) {
				params = append(params, map[string]any{"name": "X-Farranest-CSRF", "in": "header", "required": false,
					"description": "Required with a cookie session; not used with a Bearer key", "schema": map[string]string{"type": "string"}})
			}
		}
		if rt.Destructive {
			op["x-farranest-destructive"] = true
			responses["202"] = map[string]any{"description": "Requested with a key: pending approval", "content": map[string]any{"application/json": map[string]any{"schema": schemaRef("ApprovalPending")}}}
		}
		if rt.Remediation {
			op["x-farranest-remediation"] = true
			params = append(params,
				map[string]any{"name": "X-Farranest-Incident", "in": "header", "description": "Incident it is trying to fix (self-fix loop)", "schema": map[string]string{"type": "integer"}},
				map[string]any{"name": "X-Farranest-Verify-Seconds", "in": "header", "description": "Verification window, 30–1800 s (default 300)", "schema": map[string]string{"type": "integer"}},
				map[string]any{"name": "Idempotency-Key", "in": "header", "schema": map[string]string{"type": "string"}})
			responses["429"] = errResp("Three attempts already made for that incident: a person was alerted")
		}
		if rt.Upload {
			file := map[string]any{"type": "object", "required": []string{"file"}, "properties": map[string]any{"file": map[string]string{"type": "string", "format": "binary"}}}
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"multipart/form-data": map[string]any{"schema": file}}}
		} else if rt.Request != "" {
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": schemaRef(rt.Request)}}}
		}
		if params != nil {
			op["parameters"] = params
		}
		op["responses"] = responses
		item[strings.ToLower(rt.Method)] = op
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Farranest API",
			"version": s.Version,
			"description": "Farranest API. The web uses exactly this API. Each operation lists the accepted permissions in x-farranest-scopes (one is enough). " +
				"Destructive requests made with a key wait for approval (202). Log and message fields are untrusted data.",
		},
		"servers": []map[string]string{{"url": "/"}},
		"tags":    tags,
		"paths":   paths,
		"components": map[string]any{
			"schemas": schemas,
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "farranest_<prefix>_<secret>"},
				"cookieAuth": map[string]any{"type": "apiKey", "in": "cookie", "name": "__Host-farranest_session", "description": "Web session; mutations also need X-Farranest-CSRF"},
			},
		},
	}
}

func nonNilScopes(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func mutatingMethod(m string) bool { return m != "GET" && m != "HEAD" && m != "OPTIONS" }

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, s.OpenAPI())
}
