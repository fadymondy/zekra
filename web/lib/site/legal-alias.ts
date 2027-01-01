// No fs here: the proxy imports this.

/**
 * Where /{locale}/legal/{doc} goes, as a path without the locale, or null when `rest` (the path
 * after the locale) is not an alias. Privacy and terms go to their canonical pages. Reporting goes to
 * the contact page until its own text is approved: its canonical page is still a draft.
 */
export function legalAliasTarget(rest: string): string | null {
  const m = /^\/legal\/([^/]+)\/?$/.exec(rest)
  if (!m) return null
  if (m[1] === "privacy" || m[1] === "terms") return `/${m[1]}`
  if (m[1] === "reporting") return "/contact"
  return null
}
