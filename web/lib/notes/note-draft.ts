// A new note starts as a draft in the editor: nothing exists on the server until the user has
// written something, and it is then created with a title taken from the first words. The server
// rule (a note needs a title or a body) is untouched; this keeps the client from breaking it.

/** Most characters a derived title takes; the server allows 300, a tab and a row want far less. */
export const DERIVED_TITLE_MAX = 60

type Text = { title: string; description?: string; body: string }

/** True when there is nothing worth creating a note for. */
export function isBlankDraft(d: Text): boolean {
  return !d.title.trim() && !(d.description ?? "").trim() && !stripMarkdown(d.body).trim()
}

// Line-leading markdown that is not words: headings, quotes, list and task markers, fences, rules.
const LEAD = /^\s*(?:(?:#{1,6}|>+|[-*+]|\d+[.)])\s+|(?:[-*+]\s+)?\[[ xX]\]\s+|`{3,}\S*|~{3,}\S*|(?:[-*_]\s*){3,}$)/

function stripMarkdown(s: string): string {
  return s
    .split(/\r?\n/)
    .map((l) => {
      let line = l
      // A marker can stack (a task inside a quote): peel until nothing more comes off.
      for (let prev = ""; prev !== line; ) {
        prev = line
        line = line.replace(LEAD, "")
      }
      return line
    })
    .join("\n")
}

/** The first words of a body, for a title: the first line with text, without markdown markers,
 *  cut at a word boundary. "" when the body has no words. */
export function titleFromBody(body: string, max = DERIVED_TITLE_MAX): string {
  const line = stripMarkdown(body)
    .split("\n")
    .map((l) => l.replace(/[*_`~]+/g, "").replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1").replace(/\s+/g, " ").trim())
    .find((l) => l.length > 0)
  if (!line) return ""
  const chars = Array.from(line)
  if (chars.length <= max) return line
  const cut = chars.slice(0, max).join("")
  const at = cut.lastIndexOf(" ")
  // A single long token (a URL) is cut where it is rather than to nothing.
  return (at > max / 2 ? cut.slice(0, at) : cut).trim()
}

export type DraftPlan = { action: "skip" } | { action: "create"; title: string }

/** What saving a draft that has no server note yet should do. */
export function planDraftSave(d: Text): DraftPlan {
  if (isBlankDraft(d)) return { action: "skip" }
  return { action: "create", title: d.title.trim() || titleFromBody(d.body) || titleFromBody(d.description ?? "") }
}
