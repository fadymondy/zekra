"use client"

import { useParams } from "next/navigation"
import Link from "next/link"
import { Badge, Button } from "@fadymondy/nasaq/web"
import { MailIcon } from "lucide-react"

import { SectionHeader } from "@/components/page"
import { EmptyState, ErrorState, LoadingRows } from "@/components/states"
import { useTranslations } from "@/lib/i18n"
import { useMyModeration } from "@/lib/moderation"
import { useDocumentTitle } from "@/lib/title"

/** What happened to my content after a report, and how to appeal (the address in every notice). */
export default function MyModerationPage() {
  const { t, formatDate } = useTranslations()
  const { locale } = useParams<{ locale: string }>()
  useDocumentTitle(t("moderation.mine.title"))
  const mine = useMyModeration()
  const items = [
    ...(mine.data?.brains ?? []).map((b) => ({ key: `b:${b.namespace}`, kind: "brain" as const, title: b.namespace, status: b.status, at: b.at, href: `/${locale}/b/${encodeURIComponent(b.namespace)}` })),
    ...(mine.data?.notes ?? []).map((n) => ({ key: `n:${n.id}`, kind: "note" as const, title: n.title || n.id, status: n.status, at: n.at, href: n.status === "disabled" ? `/${locale}/b/${encodeURIComponent(n.namespace)}/notes?id=${n.id}` : "" })),
  ]
  const email = mine.data?.appealEmail ?? ""
  return (
    <div className="pb-10">
      <SectionHeader micro={t("account.micro")} title={t("moderation.mine.title")} description={t("moderation.mine.help")} />
      <div className="flex flex-col gap-4 p-4 md:p-6">
        {mine.error ? <ErrorState error={mine.error} /> : !mine.data ? <LoadingRows rows={2} /> : items.length === 0 ? <EmptyState title={t("moderation.mine.empty")} /> : (
          <ul className="flex flex-col gap-2" data-testid="mine-list">
            {items.map((i) => (
              <li key={i.key} className="flex flex-wrap items-center gap-2 rounded-xl border border-border bg-card px-4 py-3" data-testid="mine-row">
                <Badge variant="outline">{t(i.kind === "brain" ? "moderation.queue.kindBrain" : "moderation.queue.kindNote")}</Badge>
                {i.href ? <Link href={i.href} className="font-medium underline-offset-4 hover:underline" dir="auto">{i.title}</Link> : <span className="font-medium" dir="auto">{i.title}</span>}
                <span className="text-sm text-muted-foreground">{t(i.status === "removed" ? "moderation.mine.removed" : "moderation.mine.disabled")}</span>
                <span className="ms-auto text-xs text-muted-foreground">{formatDate(i.at)}</span>
              </li>
            ))}
          </ul>
        )}
        {email ? (
          <div className="flex flex-wrap items-center gap-3 rounded-xl bg-nq-surface-soft px-4 py-3 text-sm">
            <p className="min-w-0 flex-1">{t("moderation.mine.appeal", { email })}</p>
            <Button variant="ghost" nativeButton={false} render={<a href={`mailto:${email}?subject=${encodeURIComponent("Zekra moderation appeal")}`} />}>
              <MailIcon />
              {t("moderation.mine.appealButton")}
            </Button>
          </div>
        ) : null}
      </div>
    </div>
  )
}
