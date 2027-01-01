// One retry policy for every SWR hook in the signed-in console. SWR's default retries a failing
// request forever with a growing delay; with the API answering 503 that keeps a request in flight
// per widget for as long as the page is open. A client error (4xx) is final, a server error is
// retried a few times with backoff and then left as an error the page can show.

export const MAX_ERROR_RETRIES = 4

type Revalidate = (opts: { retryCount: number }) => void

function statusOf(err: unknown): number | undefined {
  const s = (err as { status?: unknown } | null)?.status
  return typeof s === "number" ? s : undefined
}

/** Delay before retry number `retryCount` (1-based): 2s, 4s, 8s, 16s, with a little jitter. */
export function retryDelay(retryCount: number, rand: () => number = Math.random): number {
  const base = 1000 * 2 ** Math.min(retryCount, 5)
  return Math.round(base + base * 0.2 * rand())
}

export function onErrorRetry(
  err: unknown,
  _key: string,
  _config: unknown,
  revalidate: Revalidate,
  opts: { retryCount: number },
  schedule: (fn: () => void, ms: number) => unknown = setTimeout,
): boolean {
  const status = statusOf(err)
  if (status !== undefined && status < 500) return false
  if (opts.retryCount >= MAX_ERROR_RETRIES) return false
  schedule(() => revalidate({ retryCount: opts.retryCount + 1 }), retryDelay(opts.retryCount + 1))
  return true
}
