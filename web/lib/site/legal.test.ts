import assert from "node:assert/strict"
import { describe, it } from "node:test"

import { legalAliasTarget } from "./legal-alias.ts"
import { countMarkers, isLegalDoc, LEGAL_DOCS, legalSummary, loadLegal } from "./legal.ts"

/* The legal texts ship with the site: every doc exists in both languages as a twin (same section numbers). */
const sections = (md: string) => (md.match(/^##\s+(\d+)\./gm) ?? []).map((h) => h.replace(/\D/g, ""))

describe("legal pages", () => {
  it("knows exactly the three documents", () => {
    assert.deepEqual([...LEGAL_DOCS], ["privacy", "terms", "reporting"])
    assert.equal(isLegalDoc("privacy"), true)
    assert.equal(isLegalDoc("support"), false)
    assert.equal(isLegalDoc("../etc/passwd"), false)
  })

  for (const doc of LEGAL_DOCS) {
    it(`${doc}: both languages load with a title and a body`, () => {
      const en = loadLegal(doc, "en")
      const ar = loadLegal(doc, "ar")
      assert.ok(en.title.length > 3 && ar.title.length > 3)
      assert.ok(en.body.length > 1000 && ar.body.length > 1000)
      assert.match(ar.body, /[؀-ۿ]/)
      assert.doesNotMatch(en.body, /^#\s/m, "the page header carries the title once")
    })
    it(`${doc}: the Arabic is a twin of the English (same numbered sections)`, () => {
      const en = loadLegal(doc, "en")
      const ar = loadLegal(doc, "ar")
      assert.deepEqual(sections(ar.body), sections(en.body))
    })
  }

  it("a locale that is not Arabic gets the English text", () => {
    assert.equal(loadLegal("terms", "fr").title, loadLegal("terms", "en").title)
  })

  it("counts the owner's [CONFIRM: …] / [يُؤكَّد: …] notes", () => {
    assert.equal(countMarkers("a [CONFIRM: date] b [CONFIRM: x]"), 2)
    assert.equal(countMarkers("آخر تحديث: [يُؤكَّد: تاريخ]"), 1)
    assert.equal(countMarkers("nothing to confirm"), 0)
  })

  it("summarises the first real paragraph, not the 'Last updated' line", () => {
    const s = legalSummary("Last updated: today\n\nThis is the **policy** for [everyone](https://x.y).\n\nSecond.")
    assert.equal(s, "This is the policy for everyone.")
  })
})

describe("the /legal/{doc} alias the desktop app opens", () => {
  it("sends privacy and terms to their canonical pages", () => {
    assert.equal(legalAliasTarget("/legal/privacy"), "/privacy")
    assert.equal(legalAliasTarget("/legal/terms"), "/terms")
    assert.equal(legalAliasTarget("/legal/terms/"), "/terms")
  })
  it("sends reporting to the contact page", () => {
    assert.equal(legalAliasTarget("/legal/reporting"), "/contact")
  })
  it("leaves every other path alone", () => {
    for (const p of ["/privacy", "/legal", "/legal/", "/legal/other", "/legal/privacy/extra", "/docs/legal/privacy", ""])
      assert.equal(legalAliasTarget(p), null, p)
  })
})
