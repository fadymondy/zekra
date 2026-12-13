import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { describe, it } from "node:test"

import { REPORT_REASONS } from "./moderation-reasons.ts"

const dict = (lang: string): Record<string, string> => JSON.parse(readFileSync(new URL(`../lang/moderation.${lang}.json`, import.meta.url), "utf8"))
const server = readFileSync(new URL("../../plugins/brain/internal/brain/moderation.go", import.meta.url), "utf8")

describe("report reasons", () => {
  for (const lang of ["en", "ar"]) {
    it(`every reason has a ${lang} label`, () => {
      const d = dict(lang)
      for (const r of REPORT_REASONS) assert.ok(d[`moderation.reason.${r}`]?.length > 2, `${lang}: ${r}`)
    })
  }
  it("English and Arabic carry the same keys", () => {
    assert.deepEqual(Object.keys(dict("ar")).sort(), Object.keys(dict("en")).sort())
  })
  it("the server accepts every reason the dialog offers", () => {
    const block = server.slice(server.indexOf("var reportReasons"), server.indexOf("}", server.indexOf("var reportReasons")))
    for (const r of REPORT_REASONS) assert.ok(block.includes(`"${r}"`), `server does not know ${r}`)
  })
})
