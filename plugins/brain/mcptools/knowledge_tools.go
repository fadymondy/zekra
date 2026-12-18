package mcptools

// knowledgeToolDefs are the knowledge-bank tools. A bank document is a source text
// (a spec, a policy, a contract, an article) kept VERBATIM and cut into chunks that
// are exact quotes of it. memory_recall then returns, for every chunk it finds, a
// `citation`: the document, its title, the chunk number, character offsets and the
// exact quote. Each document has an authority (primary > secondary > note) that
// ranks it, breaks ties, and decides who wins when two sources disagree.
// The idea is Hindsight's (https://github.com/hindsightai/hindsight, MIT); see
// docs/knowledge-banks.md.
var knowledgeToolDefs = []map[string]any{
	{
		"name": "document_retain",
		"description": "Add a source document to a brain's knowledge bank. The text is kept VERBATIM (nothing is " +
			"summarised or rewritten; secrets are lifted into the vault and listed in `redacted`) and cut into " +
			"chunks that are exact substrings, each indexed for memory_recall. Recall then cites the document, " +
			"chunk and offsets for what it finds. Send the same `ref` again to publish a new version (only the " +
			"chunks that changed are re-embedded, removed ones leave recall); without a `ref` the text itself is " +
			"the identity (the same text again is a no-op). `authority`: primary (official: the source of truth, " +
			"needs brain-admin rights) > secondary (default) > note; when two memories disagree the higher " +
			"authority is preferred. At most 1 MiB of text. Returns the document with its id, version, " +
			"decision (add|update|noop), retainedChunks, indexed/indexError and any conflicts it raised.",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string", "description": "the brain to store it in"},
			"text":      prop{"type": "string", "description": "the full text of the document, as written"},
			"title":     prop{"type": "string", "description": "optional (default: the first line, or the ref)"},
			"ref":       prop{"type": "string", "description": "your stable key for this document (a path, URL or id); the same ref again is a new version"},
			"uri":       prop{"type": "string", "description": "optional: where the document lives, shown in citations"},
			"authority": prop{"type": "string", "enum": []string{"primary", "secondary", "note"}, "description": "how far to trust it (default secondary; \"official\" means primary)"},
			"metadata":  prop{"type": "object", "description": "optional free-form labels (at most 16 KiB)"},
			"valid_at":  prop{"type": "string", "description": "optional RFC 3339 time the document was written, for backfills"},
		}, "namespace", "text"),
	},
	{
		"name": "document_get",
		"description": "Fetch a knowledge-bank document: title, authority, version, the chunk table (offsets, hashes, " +
			"whether each chunk is indexed) and, with include_text, the full verbatim text and every chunk's text.",
		"inputSchema": obj(prop{
			"id":           prop{"type": "string", "description": "UUID of the document"},
			"include_text": prop{"type": "boolean", "description": "also return the full text and each chunk's text (default false)"},
		}, "id"),
	},
	{
		"name":        "document_list",
		"description": "List a brain's knowledge-bank documents, newest change first (without their text; use document_get).",
		"inputSchema": obj(prop{
			"namespace": prop{"type": "string"},
			"authority": prop{"type": "string", "enum": []string{"primary", "secondary", "note"}, "description": "optional: only this level"},
			"query":     prop{"type": "string", "description": "optional: part of the title or ref"},
			"limit":     prop{"type": "integer", "description": "default 50, max 200"},
			"cursor":    prop{"type": "string", "description": "nextCursor of the previous page"},
		}, "namespace"),
	},
	{
		"name": "document_update",
		"description": "Change a document's title, uri, authority or metadata. The text is not changed here: send it " +
			"again with document_retain and the same ref. Creating, promoting, demoting or changing a primary " +
			"document needs brain-admin rights.",
		"inputSchema": obj(prop{
			"id":        prop{"type": "string", "description": "UUID of the document"},
			"title":     prop{"type": "string"},
			"uri":       prop{"type": "string"},
			"authority": prop{"type": "string", "enum": []string{"primary", "secondary", "note"}},
			"metadata":  prop{"type": "object", "description": "replaces the document's metadata"},
		}, "id"),
	},
	{
		"name": "document_delete",
		"description": "Remove a document from the knowledge bank: its chunks leave recall (what was derived from them " +
			"is marked stale) and the document is tombstoned, not erased. Deleting a primary document needs " +
			"brain-admin rights.",
		"inputSchema": obj(prop{
			"id": prop{"type": "string", "description": "UUID of the document"},
		}, "id"),
	},
}
