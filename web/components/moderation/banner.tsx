"use client"

import { ShieldAlertIcon } from "lucide-react"

import { useTranslations } from "@/lib/i18n"
import { useMyModeration } from "@/lib/moderation"

/** Shown to the owner (and admins) on content a moderator disabled: why it looks different and where to appeal. */
export function ModerationBanner({ kind, status }: { kind: "note" | "brain"; status: "disabled" | "removed" | string }) {
  const { t } = useTranslations()
  const mine = useMyModeration()
  const email = mine.data?.appealEmail ?? "info@3x1.io"
  return (
    <div role="status" data-testid="moderation-banner" className="flex items-start gap-2.5 border-b border-nq-danger/30 bg-nq-danger/10 px-4 py-2.5 text-sm text-nq-danger">
      <ShieldAlertIcon className="mt-0.5 size-4 shrink-0" />
      <p>{t(`moderation.banner.${status === "removed" ? "removed" : "disabled"}${kind === "brain" ? "Brain" : "Note"}`, { email })}</p>
    </div>
  )
}
