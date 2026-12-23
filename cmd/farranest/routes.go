package main

import (
	"strings"

	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/runbooks"
)

// partRoutes are the routes of the parts that live outside httpapi. run() adds them
// in one go, and the coverage test reads them here: a part added anywhere else is
// one that test does not see.
func partRoutes(rn *runbooks.Runner, m *mcp.Server, ch *chat.Service, hl *homelab.Service, pl *pilot.Pilot) []httpapi.Route {
	var out []httpapi.Route
	for _, r := range rn.Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, Scopes: r.Scopes, Tag: "Runbooks", Summary: r.Summary,
			OperationID: r.OperationID, Request: arraySchema(r.Request), Response: arraySchema(r.Response), Handle: r.Handler})
	}
	// MCP is a stream of JSON-RPC: it can't be re-entered through Do.
	for _, method := range []string{"POST", "GET", "DELETE"} {
		out = append(out, httpapi.Route{Method: method, Path: "/api/v1/mcp", Scopes: []string{"read"}, Tag: "MCP", Stream: true,
			Summary:     "MCP server (streamable HTTP): the visible tools depend on the key's permissions",
			OperationID: "mcp" + method[:1] + strings.ToLower(method[1:]), Response: "Object", Handle: m.ServeHTTP})
	}
	out = append(out, httpapi.Route{Method: "GET", Path: "/api/v1/mcp/tools", Scopes: []string{"read"}, Tag: "MCP",
		Summary: "MCP tools the caller can see", OperationID: "mcpTools", Response: "[]McpTool", Handle: m.ServeTools})
	for _, r := range ch.Routes() {
		rt := httpapi.Route{Method: r.Method, Path: r.Path, Tag: "Chat", Summary: r.Summary, OperationID: r.OperationID,
			Request: arraySchema(r.Request), Response: arraySchema(r.Response), PersonOnly: true, Handle: r.Handler}
		if r.Admin {
			rt.Scopes = []string{"admin"}
		}
		if r.Stream {
			rt.Stream, rt.ContentType = true, "text/event-stream"
		}
		out = append(out, rt)
	}
	for _, r := range hl.Routes() {
		out = append(out, httpapi.Route{Method: r.Method, Path: r.Path, Scopes: []string{r.Scope}, Tag: "Homelab", Summary: r.Summary,
			OperationID: r.OperationID, Request: arraySchema(r.Request), Response: arraySchema(r.Response), Handle: r.Handler})
	}
	return append(out, pilotRoutes(pl)...)
}
