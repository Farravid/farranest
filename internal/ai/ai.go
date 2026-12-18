// Package ai assesses the risk of an update from its release notes
// (ARCHITECTURE.md, «Container updates») and proposes fixes for a failed one, through
// the update agent (internal/agentes, which calls the model via internal/llm).
//
// Release notes are untrusted: they go inside a delimited block of a fixed
// prompt, the answer must be strict JSON with a known shape, and the AI can
// only raise the risk the heuristic found, never lower it.
package ai
