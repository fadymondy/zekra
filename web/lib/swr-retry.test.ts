import assert from "node:assert/strict"
import { describe, it } from "node:test"

import { MAX_ERROR_RETRIES, onErrorRetry, retryDelay } from "./swr-retry.ts"

const run = (err: unknown, retryCount: number) => {
  const calls: { ms: number; fire: () => void }[] = []
  const seen: number[] = []
  const did = onErrorRetry(err, "k", {}, (o) => seen.push(o.retryCount), { retryCount }, (fn, ms) => calls.push({ ms, fire: fn }))
  calls.forEach((c) => c.fire())
  return { did, scheduled: calls.length, seen }
}

describe("swr retry policy", () => {
  it("never retries a client error", () => {
    for (const status of [400, 401, 403, 404, 422]) assert.equal(run({ status }, 0).did, false)
  })
  it("retries a server error with an incremented count", () => {
    const r = run({ status: 503 }, 0)
    assert.equal(r.did, true)
    assert.deepEqual(r.seen, [1])
  })
  it("retries a network error (no status)", () => {
    assert.equal(run(new TypeError("Failed to fetch"), 0).did, true)
  })
  it("stops after the cap, so a 503 does not poll forever", () => {
    assert.equal(run({ status: 503 }, MAX_ERROR_RETRIES - 1).did, true)
    const last = run({ status: 503 }, MAX_ERROR_RETRIES)
    assert.equal(last.did, false)
    assert.equal(last.scheduled, 0)
  })
  it("backs off", () => {
    const zero = () => 0
    assert.deepEqual([1, 2, 3, 4].map((n) => retryDelay(n, zero)), [2000, 4000, 8000, 16000])
  })
})
