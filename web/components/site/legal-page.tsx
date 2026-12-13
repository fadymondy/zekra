import Link from "next/link"
import { ArrowLeftIcon } from "lucide-react"
import ReactMarkdown from "react-markdown"
import remarkGfm from "remark-gfm"

import { SiteFooter } from "@/components/site/site-footer"
import { SiteHeader } from "@/components/site/site-header"
import { headingId, PROSE } from "@/lib/site/docs"
import type { Landing } from "@/lib/site/landing"
import { LEGAL_DOCS, LEGAL_LABEL, type LegalDoc, type LegalText } from "@/lib/site/legal"
import { cn } from "@/lib/utils"

function textOf(node: React.ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node)
  if (Array.isArray(node)) return node.map(textOf).join("")
  if (node && typeof node === "object" && "props" in node) {
    return textOf((node as { props: { children?: React.ReactNode } }).props.children)
  }
  return ""
}

/*
One legal page on zekra.dev. Unlike the docs (English source text inside an Arabic frame) the body
here IS in the reader's language, so it follows the page direction.
*/
export function LegalPage({
  spec,
  locale,
  doc,
  text,
}: {
  spec: Landing
  locale: string
  doc: LegalDoc
  text: LegalText
}) {
  const ar = locale === "ar"
  const lang = ar ? "ar" : "en"
  return (
    <div className="relative isolate flex min-h-screen flex-col bg-background text-foreground [--header-height:--spacing(14)]">
      <SiteHeader spec={spec} locale={locale} path={`/${doc}`} anchorBase={`/${locale}`} maxWidth="max-w-[900px]" />
      <main className="flex max-w-screen flex-1 flex-col overflow-x-clip px-2">
        <div className="mx-auto w-full max-w-[900px] flex-1 border-x border-border">
          <div className="h-10" />
          <div className="flex flex-wrap items-center justify-between gap-3 border-y border-border p-3">
            <Link
              href={`/${locale}`}
              className="flex items-center gap-1.5 px-1 font-mono text-sm text-muted-foreground transition-colors hover:text-foreground"
            >
              <ArrowLeftIcon className="size-4 rtl:-scale-x-100" />
              {spec.name}
            </Link>
            <nav aria-label={ar ? "الصفحات القانونية" : "Legal pages"} className="flex flex-wrap gap-x-4 gap-y-1">
              {LEGAL_DOCS.map((d) => (
                <Link
                  key={d}
                  href={`/${locale}/${d}`}
                  aria-current={d === doc ? "page" : undefined}
                  className={cn(
                    "text-[13px] transition-colors hover:text-foreground",
                    d === doc ? "font-medium text-foreground" : "text-muted-foreground",
                  )}
                >
                  {LEGAL_LABEL[d][lang]}
                </Link>
              ))}
            </nav>
          </div>
          <header className="border-b border-border px-4 py-8">
            <h1 className="text-3xl font-medium tracking-tight text-balance sm:text-4xl">{text.title}</h1>
          </header>
          <article lang={lang} dir={ar ? "rtl" : "ltr"} className={cn(PROSE, "px-4 py-8 [&_table]:block [&_table]:max-w-full [&_table]:overflow-x-auto")}>
            <ReactMarkdown
              remarkPlugins={[remarkGfm]}
              components={{
                h2: ({ children }) => <h2 id={headingId(textOf(children))}>{children}</h2>,
                h3: ({ children }) => <h3 id={headingId(textOf(children))}>{children}</h3>,
                a: ({ href, children }) => {
                  const external = /^https?:\/\//.test(href ?? "")
                  return (
                    <a href={href} {...(external ? { target: "_blank", rel: "noreferrer" } : {})}>
                      {children}
                    </a>
                  )
                },
              }}
            >
              {text.body}
            </ReactMarkdown>
          </article>
        </div>
      </main>
      <SiteFooter spec={spec} locale={locale} path={`/${doc}`} maxWidth="max-w-[900px]" />
    </div>
  )
}
