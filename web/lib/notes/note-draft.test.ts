import assert from "node:assert/strict"
import { describe, test } from "node:test"

import { DERIVED_TITLE_MAX, isBlankDraft, planDraftSave, titleFromBody } from "./note-draft.ts"

/*
"New note" used to post a blank title and body, which the server refuses (400), so the editor never
opened. The editor now opens on a draft; these are the rules for when that draft becomes a note.
*/

const d = (over: Partial<{ title: string; description: string; body: string }> = {}) => ({ title: "", description: "", body: "", ...over })

describe("an empty draft creates nothing", () => {
  test("nothing typed", () => {
    assert.deepEqual(planDraftSave(d()), { action: "skip" })
  })
  test("only whitespace and empty markdown", () => {
    assert.equal(isBlankDraft(d({ title: "  ", body: "\n  \n" })), true)
    assert.equal(isBlankDraft(d({ body: "# \n- \n> " })), true)
  })
})

describe("a draft with content is created with the first words as title", () => {
  test("body only", () => {
    assert.deepEqual(planDraftSave(d({ body: "Buy milk and eggs\nfrom the corner shop" })), { action: "create", title: "Buy milk and eggs" })
  })
  test("a typed title wins over the body", () => {
    assert.deepEqual(planDraftSave(d({ title: " Groceries ", body: "Buy milk" })), { action: "create", title: "Groceries" })
  })
  test("title only is enough", () => {
    assert.deepEqual(planDraftSave(d({ title: "Ideas" })), { action: "create", title: "Ideas" })
  })
  test("description only falls back to it", () => {
    assert.deepEqual(planDraftSave(d({ description: "A summary" })), { action: "create", title: "A summary" })
  })
  test("markers and rules alone are not content", () => {
    const p = planDraftSave(d({ body: "```\n```\n***" }))
    assert.equal(p.action, "skip")
  })
})

describe("titleFromBody", () => {
  test("drops markdown markers and the first empty lines", () => {
    assert.equal(titleFromBody("\n\n## **Plan** for _Monday_"), "Plan for Monday")
    assert.equal(titleFromBody("- [ ] call the bank"), "call the bank")
    assert.equal(titleFromBody("> 1. quoted item"), "quoted item")
    assert.equal(titleFromBody("[the docs](https://example.com/x) first"), "the docs first")
  })
  test("cuts at a word boundary, not mid-word", () => {
    const t = titleFromBody("word ".repeat(40))
    assert.ok(Array.from(t).length <= DERIVED_TITLE_MAX)
    assert.equal(t.endsWith("word"), true)
  })
  test("a long single token is cut, not dropped", () => {
    assert.equal(Array.from(titleFromBody("x".repeat(200))).length, DERIVED_TITLE_MAX)
  })
  test("Arabic text keeps its letters", () => {
    assert.equal(titleFromBody("# قائمة المشتريات\nحليب وبيض"), "قائمة المشتريات")
    assert.ok(Array.from(titleFromBody("كلمة ".repeat(50))).length <= DERIVED_TITLE_MAX)
  })
  test("emoji are not split", () => {
    const t = titleFromBody("😀".repeat(100))
    assert.equal(Array.from(t).length, DERIVED_TITLE_MAX)
  })
})
