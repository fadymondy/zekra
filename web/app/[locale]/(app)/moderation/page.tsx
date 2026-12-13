"use client"

import { useParams } from "next/navigation"

import { ModerationQueue } from "@/components/moderation/queue"
import { SectionHeader } from "@/components/page"
import { ForbiddenState } from "@/components/states-extra"
import { LoadingRows } from "@/components/states"
import { useTranslations } from "@/lib/i18n"
import { isModerator } from "@/lib/moderation"
import { useMe } from "@/lib/queries"
import { useDocumentTitle } from "@/lib/title"

/** The moderation queue: reports of shared brains and notes, for moderators and admins. The API enforces the role. */
export default function ModerationPage() {
  const { t } = useTranslations()
  const { locale } = useParams<{ locale: string }>()
  const me = useMe()
  useDocumentTitle(t("moderation.queue.title"))
  if (!me.data && !me.error) return <LoadingRows rows={3} />
  if (!isModerator(me.data)) return <ForbiddenState />
  return (
    <div className="pb-10">
      <SectionHeader micro={t("moderation.micro")} title={t("moderation.queue.title")} description={t("moderation.queue.help")} />
      <ModerationQueue locale={locale} />
    </div>
  )
}
