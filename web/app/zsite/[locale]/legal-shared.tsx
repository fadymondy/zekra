import type { Metadata } from "next"
import { notFound } from "next/navigation"

import { LegalPage } from "@/components/site/legal-page"
import { SITE_LOCALES } from "@/lib/site/config"
import { landing } from "@/lib/site/landing"
import { isLegalDoc, LEGAL_LABEL, legalSummary, loadLegal } from "@/lib/site/legal"
import { sitePageMeta } from "@/lib/site/seo"

/** Metadata for /{locale}/{doc} and /{locale}/legal/{doc}: the canonical URL is always /{locale}/{doc}. */
export function legalMetadata(locale: string, doc: string): Metadata {
  if (!isLegalDoc(doc) || !(SITE_LOCALES as readonly string[]).includes(locale)) return {}
  const text = loadLegal(doc, locale)
  const title = `${LEGAL_LABEL[doc][locale === "ar" ? "ar" : "en"]} — ${landing(locale).name}`
  const meta = sitePageMeta({ locale, path: `/${doc}`, title, description: legalSummary(text.body) || title })
  // A page that still carries an owner's [CONFIRM: …] note is a draft: keep it out of search.
  return text.markers > 0 ? { ...meta, robots: { index: false, follow: false } } : meta
}

export function renderLegal(locale: string, doc: string) {
  if (!isLegalDoc(doc) || !(SITE_LOCALES as readonly string[]).includes(locale)) notFound()
  return <LegalPage spec={landing(locale)} locale={locale} doc={doc} text={loadLegal(doc, locale)} />
}
