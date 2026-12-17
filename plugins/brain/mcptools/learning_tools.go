package mcptools

import "strings"

// learningToolDefs are the learning-layer tools: typed experiences (a failed tool call, a
// correction from the user, what worked) and the mental models consolidated from them.
// The idea comes from Hindsight (https://github.com/hindsightai/hindsight, MIT); see
// docs/learning.md. A mental model's text is stored as a memory, so memory_recall returns
// it with everything else.
var learningToolDefs = []map[string]any{
	{
		"name": "experience_retain",
		"description": "Record something that HAPPENED to you and what it teaches: a tool call that failed, a correction " +
			"from the user, a task that failed or worked, or feedback. Typed, so it can be consolidated later " +
			"(mental_model_reflect). Put the lesson in `lesson`: what to do differently, or keep doing. Never put " +
			"secrets in `evidence`; they are redacted, but do not rely on it. Each call is its own experience " +
			"(repeats are counted, not merged); pass `ref` to make a retry idempotent.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string", "description": "the brain to write to (write-checked)"},
			"kind":      prop{"type": "string", "enum": []string{"user_correction", "tool_failure", "task_failure", "user_feedback", "task_success"}},
			"subject":   prop{"type": "string", "description": "what it was about: a tool name, a topic, a task type (experiences are grouped by subject)"},
			"summary":   prop{"type": "string", "description": "what happened, in a sentence or two"},
			"lesson":    prop{"type": "string", "description": "what to do differently next time (or keep doing)"},
			"outcome":   prop{"type": "string", "enum": []string{"failed", "succeeded", "corrected", "partial"}},
			"evidence":  prop{"type": "object", "description": "up to 8 short key/value facts: an error code, the user's exact words", "additionalProperties": prop{"type": "string"}},
			"session":   prop{"type": "string", "description": "the session or run id it happened in"},
			"ref":       prop{"type": "string", "description": "optional idempotency key: the same ref again replaces the experience"},
		}, "namespace", "kind", "subject", "summary"),
	},
	{
		"name":        "experience_list",
		"description": "List a brain's recorded experiences, newest first, optionally by kind, subject or date.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"kinds":     prop{"type": "array", "items": prop{"type": "string"}, "description": "only these kinds"},
			"subjects":  prop{"type": "array", "items": prop{"type": "string"}, "description": "only these subjects (case-insensitive)"},
			"since":     prop{"type": "string", "description": "RFC 3339 time: only experiences from then on"},
			"limit":     prop{"type": "integer", "description": "default 50, max 500"},
		}, "namespace"),
	},
	{
		"name": "mental_model_define",
		"description": "Create (or change the question and scope of) a mental model: a standing answer to a question about " +
			"the agent's own experience, e.g. name=\"tool-pitfalls\", question=\"Which tools fail and what should I do instead?\". " +
			"`kinds` and `subjects` narrow which experiences it is built from (empty = all). It has no text until " +
			"mental_model_reflect runs.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"name":      prop{"type": "string", "description": "a slug: lower-case letters, digits, - and _, up to 64 characters"},
			"question":  prop{"type": "string", "description": "what the model answers"},
			"kinds":     prop{"type": "array", "items": prop{"type": "string"}, "description": "experience kinds in scope (empty = all)"},
			"subjects":  prop{"type": "array", "items": prop{"type": "string"}, "description": "subjects in scope (empty = all)"},
		}, "namespace", "name"),
	},
	{
		"name": "mental_model_get",
		"description": "Read a mental model with its current text, state (version, how many experiences it was built from, " +
			"how many newer ones are pending) and scope. Without `name`, list the brain's models (no texts). " +
			"A read, with no retrieval and no model call: boot with it instead of rediscovering the lesson. " +
			"memory_recall also returns the text of a model as a memory.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"name":      prop{"type": "string", "description": "omit to list"},
		}, "namespace"),
	},
	{
		"name": "mental_model_reflect",
		"description": "Consolidate: rebuild one mental model (or, without `name`, all of the brain's models) from the " +
			"experiences in scope. The text is only rewritten when it changed. Run it after recording experiences, " +
			"or when mental_model_get shows pending experiences.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"name":      prop{"type": "string", "description": "omit to reflect on all models"},
		}, "namespace"),
	},
	{
		"name":        "mental_model_delete",
		"description": "Delete a mental model and retire its memory. The experiences it was built from stay.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"name":      prop{"type": "string"},
		}, "namespace", "name"),
	},
}

// csv joins a JSON array of strings for a query parameter.
func csv(v any) string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return strings.Join(out, ",")
}
