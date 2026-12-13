import type { Metadata } from "next"

import { legalMetadata, renderLegal } from "../legal-shared"

type Params = Promise<{ locale: string; doc: string }>

// /{locale}/privacy, /terms and /reporting: the canonical legal pages. Any other single
// segment is not a page of the site (404, as before).
export async function generateMetadata({ params }: { params: Params }): Promise<Metadata> {
  const { locale, doc } = await params
  return legalMetadata(locale, doc)
}

export default async function LegalPageRoute({ params }: { params: Params }) {
  const { locale, doc } = await params
  return renderLegal(locale, doc)
}
