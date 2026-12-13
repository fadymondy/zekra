"use client"

import { useState } from "react"
import Link from "next/link"
import { ExternalLinkIcon, RotateCcwIcon } from "lucide-react"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  Badge,
  Button,
  Chip,
  ChipGroup,
  Textarea,
  toast,
} from "@fadymondy/nasaq/web"
import { useSWRConfig } from "swr"

import { EmptyState, ErrorState, LoadingRows } from "@/components/states"
import { ApiError } from "@/lib/api"
import { useTranslations } from "@/lib/i18n"
import { moderationApi, useModerationAudit, useReports, type AuditRow, type Report, type ReportAction } from "@/lib/moderation"

const TABS = ["open", "disabled", "removed", "dismissed"] as const

/*
The moderators' queue: every report, the target it points at, and the three decisions. Disable hides the content from
everyone except its owner and admins; Remove hides it from the owner too; Dismiss leaves it. A closed report of a
disabled or removed target can be Restored (an upheld appeal). Every step lands in the audit log tab.
*/
export function ModerationQueue({ locale }: { locale: string }) {
  const { t } = useTranslations()
  const [tab, setTab] = useState<(typeof TABS)[number] | "audit">("open")
  return (
    <div className="flex flex-col gap-4 p-4 md:p-6">
      <ChipGroup aria-label={t("moderation.queue.title")} value={tab} onValueChange={(v) => setTab(v as typeof tab)}>
        {TABS.map((s) => (
          <Chip key={s} value={s} data-testid={`queue-tab-${s}`}>
            {t(`moderation.queue.${s}`)}
          </Chip>
        ))}
        <Chip value="audit" data-testid="queue-tab-audit">
          {t("moderation.queue.audit")}
        </Chip>
      </ChipGroup>
      {tab === "audit" ? <AuditTable /> : <ReportList status={tab} locale={locale} />}
    </div>
  )
}

function ReportList({ status, locale }: { status: (typeof TABS)[number]; locale: string }) {
  const { t } = useTranslations()
  const list = useReports(status)
  if (list.error) return <ErrorState error={list.error} />
  if (!list.data) return <LoadingRows rows={3} />
  const reports = list.data.reports ?? []
  if (reports.length === 0) return <EmptyState title={t("moderation.queue.empty")} />
  return (
    <ul className="flex flex-col gap-3" data-testid="queue-list">
      {reports.map((r) => (
        <ReportCard key={r.id} report={r} locale={locale} onChanged={() => void list.mutate()} />
      ))}
    </ul>
  )
}

function ReportCard({ report: r, locale, onChanged }: { report: Report; locale: string; onChanged: () => void }) {
  const { t, formatDate } = useTranslations()
  const { mutate } = useSWRConfig()
  const [note, setNote] = useState("")
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState<ReportAction | null>(null)
  const tg = r.target

  async function run(action: ReportAction | "restore") {
    setBusy(true)
    try {
      if (action === "restore") await moderationApi.restore(r.targetKind, r.targetId, note.trim())
      else await moderationApi.resolve(r.id, action, note.trim())
      toast.success(t("moderation.action.done"))
      setNote("")
      onChanged()
      void mutate("/api/moderation/audit")
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : t("common.networkError"))
    } finally {
      setBusy(false)
      setConfirm(null)
    }
  }

  const live = r.status === "open"
  const restorable = !live && (r.status === "disabled" || r.status === "removed") && tg?.moderation
  return (
    <li className="rounded-xl border border-border bg-card p-4" data-testid="queue-row" data-report-id={r.id} data-status={r.status}>
      <div className="flex flex-wrap items-center gap-2">
        <Badge>{t(r.targetKind === "brain" ? "moderation.queue.kindBrain" : "moderation.queue.kindNote")}</Badge>
        <Badge variant="outline">{t(`moderation.reason.${r.reason}`)}</Badge>
        {tg?.moderation ? <Badge variant="outline">{t(`moderation.queue.state.${tg.moderation}`)}</Badge> : null}
        <span className="ms-auto text-xs text-muted-foreground">{formatDate(r.createdAt, { dateStyle: "medium", timeStyle: "short" })}</span>
      </div>

      <h3 className="mt-2 text-base font-medium" dir="auto">
        {tg?.exists === false ? t("moderation.queue.gone") : tg?.title || r.targetId}
      </h3>
      {tg?.body ? (
        <p className="mt-1 line-clamp-4 whitespace-pre-wrap text-sm text-muted-foreground" dir="auto">
          {tg.body}
        </p>
      ) : null}
      {r.details ? (
        <blockquote className="mt-2 border-s-2 border-border ps-3 text-sm" dir="auto">
          {r.details}
        </blockquote>
      ) : null}

      <p className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
        <span>{t("moderation.queue.reportedBy", { who: r.reporter })}</span>
        {tg?.owner ? <span>{t("moderation.queue.owner", { who: tg.owner })}</span> : null}
        {tg?.notes ? <span>{t("moderation.queue.noteCount", { n: tg.notes })}</span> : null}
        <span dir="ltr">{r.namespace}</span>
        {tg?.link && tg.exists ? (
          <Link href={`/${locale}${tg.link}`} className="inline-flex items-center gap-1 underline underline-offset-4">
            <ExternalLinkIcon className="size-3" />
            {t("moderation.queue.openTarget")}
          </Link>
        ) : null}
      </p>
      {r.resolutionNote ? <p className="mt-2 text-xs text-muted-foreground">“{r.resolutionNote}”</p> : null}

      {live || restorable ? (
        <div className="mt-3 flex flex-col gap-2">
          <Textarea rows={2} value={note} maxLength={1000} placeholder={t("moderation.action.noteLabel")} onChange={(e) => setNote(e.target.value)} />
          <div className="flex flex-wrap gap-2">
            {live ? (
              <>
                <Button variant="primary" disabled={busy} onClick={() => setConfirm("disable")} data-testid="action-disable">
                  {t("moderation.action.disable")}
                </Button>
                <Button variant="danger" disabled={busy} onClick={() => setConfirm("remove")} data-testid="action-remove">
                  {t("moderation.action.remove")}
                </Button>
                <Button variant="ghost" disabled={busy} onClick={() => void run("dismiss")} data-testid="action-dismiss">
                  {t("moderation.action.dismiss")}
                </Button>
              </>
            ) : (
              <Button variant="ghost" disabled={busy} onClick={() => void run("restore")} data-testid="action-restore">
                <RotateCcwIcon />
                {t("moderation.action.restore")}
              </Button>
            )}
          </div>
        </div>
      ) : null}

      <AlertDialog open={confirm !== null} onOpenChange={(o) => !o && setConfirm(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{confirm ? t(`moderation.action.${confirm}`) : ""}</AlertDialogTitle>
            <AlertDialogDescription>
              {t(confirm === "remove" ? "moderation.action.confirmRemove" : "moderation.action.confirmDisable")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction variant={confirm === "remove" ? "danger" : undefined} onClick={() => confirm && void run(confirm)} data-testid="action-confirm">
              {confirm ? t(`moderation.action.${confirm}`) : ""}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </li>
  )
}

function AuditTable() {
  const { t, formatDate } = useTranslations()
  const audit = useModerationAudit(true)
  if (audit.error) return <ErrorState error={audit.error} />
  if (!audit.data) return <LoadingRows rows={3} />
  const rows: AuditRow[] = audit.data.audit ?? []
  if (rows.length === 0) return <EmptyState title={t("moderation.audit.empty")} />
  return (
    <div className="overflow-x-auto rounded-xl border border-border" data-testid="audit-table">
      <table className="w-full min-w-[40rem] text-start text-sm">
        <thead className="bg-muted/40 text-xs text-muted-foreground">
          <tr>
            {["when", "who", "action", "target", "note"].map((c) => (
              <th key={c} className="px-3 py-2 text-start font-medium">
                {t(`moderation.audit.col.${c}`)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((a) => (
            <tr key={a.id} className="border-t border-border align-top">
              <td className="px-3 py-2 whitespace-nowrap">{formatDate(a.at, { dateStyle: "medium", timeStyle: "short" })}</td>
              <td className="px-3 py-2" dir="ltr">{a.actor}</td>
              <td className="px-3 py-2">{a.action}</td>
              <td className="px-3 py-2" dir="ltr">
                {a.targetKind}:{a.targetId.slice(0, 8)} <span className="text-muted-foreground">{a.namespace}</span>
              </td>
              <td className="px-3 py-2" dir="auto">{a.note}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
