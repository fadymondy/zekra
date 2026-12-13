import type { Metadata } from "next"

import { legalMetadata, renderLegal } from "../../legal-shared"

type Params = Promise<{ locale: string; doc: string }>

// /{locale}/legal/{doc}: the address the desktop app opens. Same page as /{locale}/{doc}.
export async function generateMetadata({ params }: { params: Params }): Promise<Metadata> {
  const { locale, doc } = await params
  return legalMetadata(locale, doc)
}

export default async function LegalDocPage({ params }: { params: Params }) {
  const { locale, doc } = await params
  return renderLegal(locale, doc)
}
