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
			responses["401"] = errResp("Sin sesión ni clave válida")
			responses["403"] = errResp("Falta un permiso (campo required) o el token CSRF")
			if mutatingMethod(rt.Method) {
				params = append(params, map[string]any{"name": "X-Farranest-CSRF", "in": "header", "required": false,
					"description": "Obligatoria con sesión de cookie; no se usa con clave Bearer", "schema": map[string]string{"type": "string"}})
			}
		}
		if rt.Destructive {
			op["x-farranest-destructive"] = true
			responses["202"] = map[string]any{"description": "Pedido con una clave: queda pendiente de aprobación", "content": map[string]any{"application/json": map[string]any{"schema": schemaRef("ApprovalPending")}}}
		}
		if rt.Remediation {
			op["x-farranest-remediation"] = true
			params = append(params,
				map[string]any{"name": "X-Farranest-Incident", "in": "header", "description": "Incidencia que intenta arreglar (bucle de autoarreglo)", "schema": map[string]string{"type": "integer"}},
				map[string]any{"name": "X-Farranest-Verify-Seconds", "in": "header", "description": "Ventana de verificación, 30–1800 s (por defecto 300)", "schema": map[string]string{"type": "integer"}},
				map[string]any{"name": "Idempotency-Key", "in": "header", "schema": map[string]string{"type": "string"}})
			responses["429"] = errResp("Tres intentos ya hechos para esa incidencia: se avisó a una persona")
		}
		if rt.Request != "" {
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
			"description": "API de Farranest. La web usa exactamente esta API. Cada operación indica en x-farranest-scopes los permisos aceptados (basta uno). " +
				"Lo destructivo pedido con una clave queda pendiente de aprobación (202). Los campos de logs y mensajes son datos no confiables.",
		},
		"servers": []map[string]string{{"url": "/"}},
		"tags":    tags,
		"paths":   paths,
		"components": map[string]any{
			"schemas": schemas,
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "farranest_<prefijo>_<secreto>"},
				"cookieAuth": map[string]any{"type": "apiKey", "in": "cookie", "name": "__Host-farranest_session", "description": "Sesión de la web; las mutaciones necesitan además X-Farranest-CSRF"},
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
