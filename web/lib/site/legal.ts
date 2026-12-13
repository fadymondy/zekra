import { readFileSync } from "node:fs"
import path from "node:path"

/*
zekra.dev's legal pages: Privacy Policy, Terms of Service and "How to report content and how we
act". The texts are written by Reem (Legal) and live in content/legal/{doc}.{locale}.md, one file
per language, the Arabic a twin of the English with the same section numbers.

Two URLs serve each page, so every link already in the wild keeps working:
  /{locale}/{doc}          the canonical page (mobile app, store listings, WinGet PrivacyUrl)
  /{locale}/legal/{doc}    what the desktop app links to
Both render the same page; /legal/{doc} names the canonical URL in <link rel="canonical">.
*/

export const LEGAL_DOCS = ["privacy", "terms", "reporting"] as const
export type LegalDoc = (typeof LEGAL_DOCS)[number]

export function isLegalDoc(v: string): v is LegalDoc {
  return (LEGAL_DOCS as readonly string[]).includes(v)
}

export const LEGAL_LABEL: Record<LegalDoc, { en: string; ar: string }> = {
  privacy: { en: "Privacy Policy", ar: "سياسة الخصوصية" },
  terms: { en: "Terms of Service", ar: "شروط الخدمة" },
  reporting: { en: "Reporting content", ar: "الإبلاغ عن المحتوى" },
}

export type LegalText = { title: string; body: string; markers: number }

/** [CONFIRM: …] (English) and [يُؤكَّد: …] (Arabic): a note to the owner that must be gone before launch. */
const MARKER = /\[(?:CONFIRM|يُؤكَّد)[:：]?/g

export function countMarkers(markdown: string): number {
  return (markdown.match(MARKER) ?? []).length
}

export function loadLegal(doc: LegalDoc, locale: string): LegalText {
  const lang = locale === "ar" ? "ar" : "en"
  const file = path.join(/* turbopackIgnore: true */ process.cwd(), "content", "legal", `${doc}.${lang}.md`)
  const raw = readFileSync(file, "utf8")
  const first = raw.match(/^\s*#\s+(.+)$/m)
  return {
    title: (first?.[1] ?? LEGAL_LABEL[doc][lang]).trim(),
    body: raw.replace(/^\s*#\s+[^\n]+\n+/, ""),
    markers: countMarkers(raw),
  }
}

/** First paragraph after the "Last updated" line, plain text — the meta description. */
export function legalSummary(body: string, max = 180): string {
  const para = body
    .split(/\n{2,}/)
    .map((p) => p.trim())
    .find((p) => p && !/^(#|>|\||[-*+] |\d+\. |<|(Last updated|آخر تحديث))/.test(p))
  const text = (para ?? "").replace(/[*_`]|\[([^\]]+)\]\([^)]*\)/g, "$1").replace(/\s+/g, " ")
  return text.length <= max ? text : `${text.slice(0, max - 1).trimEnd()}…`
}
