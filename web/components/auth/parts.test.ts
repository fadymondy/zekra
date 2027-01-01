import assert from "node:assert/strict"
import { describe, test } from "node:test"

import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"

import { ErrorLine } from "./parts.tsx"

/*
The auth forms show a failed submit (wrong code, wrong password, …) through ErrorLine. It
used to render a bare Base UI FieldError outside any Field, which throws ("Base UI: FieldRootContext
is missing", error 28) the moment an error is set: the whole form unmounted and the code box
with it. These render the real component.
*/

describe("auth ErrorLine", () => {
  test("renders nothing when there is no error", () => {
    assert.equal(renderToStaticMarkup(h(ErrorLine, { error: null })), "")
  })

  test("renders the message as an alert instead of throwing", () => {
    const html = renderToStaticMarkup(h(ErrorLine, { error: "That code is not right." }))
    assert.match(html, /That code is not right\./)
    assert.match(html, /role="alert"/)
  })

  test("renders a non-Latin message too", () => {
    const html = renderToStaticMarkup(h(ErrorLine, { error: "الرمز غير صحيح" }))
    assert.match(html, /الرمز غير صحيح/)
  })
})
