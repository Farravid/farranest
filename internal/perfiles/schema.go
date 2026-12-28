package perfiles

// The answers of the contracts, as JSON schemas. The diagrams' and the
// inventory's have no fixed keys, so they have none.
var (
	text  = map[string]any{"type": "string"}
	texts = map[string]any{"type": "array", "items": text}
	level = oneOf("low", "medium", "high")

	riskSchema = object("summary", text, "risk", level, "breaking", texts, "migrations", texts, "newEnv", texts)

	beforeSchema = object("verdict", oneOf("proceed", "wait"), "text", text, "checks", texts)
	afterSchema  = object("verdict", oneOf("ok", "review", "broken"), "text", text)
	systemSchema = object("verdict", oneOf("ok", "review", "problem"), "text", text)

	fixSchema = object("explanation", text, "confidence", level,
		"edits", listOf(object("file", text, "find", text, "replace", text)),
		"env", listOf(object("file", text, "key", text, "value", text)))

	diagnosisSchema = object("summary", text, "cause", text, "confidence", level, "evidence", texts, "ruledOut", texts, "recommendation", text)

	noteSchema = object("cause", text, "quote", text, "same", map[string]any{"type": "integer"})

	reviewSchema = object("findings", listOf(object("key", text, "tell", map[string]any{"type": "boolean"}, "why", text, "todo", text)),
		"also", listOf(object("kind", oneOf("log_errors", "broken_connection"), "container", text, "quote", text, "why", text, "todo", text)))
)

// object has these keys, name and schema in turn, all of them required and no
// other: servers impose a schema only like that.
func object(keys ...any) map[string]any {
	props, names := map[string]any{}, []string{}
	for i := 0; i < len(keys); i += 2 {
		props[keys[i].(string)] = keys[i+1]
		names = append(names, keys[i].(string))
	}
	return map[string]any{"type": "object", "properties": props, "required": names, "additionalProperties": false}
}

func oneOf(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }

func listOf(item map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": item}
}
