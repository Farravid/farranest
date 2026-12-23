package mcp

import (
	"net/url"

	"github.com/farravid/farranest/internal/llm"
)

// What these two return is written by Farranest or by the person who runs it,
// so it reaches the model as guidance and not as data from outside (Trusted).
var knowledgeTools = []tool{
	{Name: "search_knowledge", Title: "Search the docs and skills", Scopes: read, Class: Look, Idempotent: true, Trusted: true,
		Description: "Searches Farranest's documentation and the skills: how something is done, where a setting is, what a word means. Use it before saying that something can't be done. The documentation is in English: search with English words. It returns fragments; read_knowledge gives the whole text of a ref.",
		Params:      []param{{Name: "query", Type: "string", Desc: "Words to look for.", Required: true}},
		Build: func(a args) call {
			return call{Method: "GET", Path: withQuery("/api/v1/knowledge/search", url.Values{"q": {a.str("query")}})}
		}},
	{Name: "read_knowledge", Title: "Read a skill or the docs", Scopes: read, Class: Look, Idempotent: true, Trusted: true, Plain: "text", Catalog: true,
		Description: "Reads a skill whole, or a page or section of the documentation. A skill says what to look at and in what order, how to tell the causes apart, which tool fixes each one and how to check it.",
		Params:      []param{{Name: "ref", Type: "string", Desc: "A skill's name, or a ref that search_knowledge returned.", Required: true}},
		Build: func(a args) call {
			return call{Method: "GET", Path: withQuery("/api/v1/knowledge/read", url.Values{"ref": {a.str("ref")}})}
		}},
}

// describe is the tool's description, with the catalog of skills in the one
// that reads them.
func (s *Server) describe(t *tool) string {
	if t.Catalog && s.Catalog != nil {
		if c := s.Catalog(); c != "" {
			return t.Description + " Read the one that matches the problem before proposing a fix.\n" + c
		}
	}
	return t.Description
}

// ForModel is the result as an assistant reads it: marked as data from outside,
// unless it is guidance of Farranest's.
func (r Result) ForModel(tool string) string {
	if r.Trusted {
		return r.Text
	}
	return llm.Wrap(tool, r.Text)
}
