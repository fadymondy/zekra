"use client"

import { useState, type ReactNode } from "react"
import { FlagIcon } from "lucide-react"
import { Button, Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, Field, FieldLabel, Textarea, toast } from "@fadymondy/nasaq/web"

import { ApiError } from "@/lib/api"
import { useTranslations } from "@/lib/i18n"
import { moderationApi, REPORT_REASONS, type TargetKind } from "@/lib/moderation"

const LINK_MARK = "\u0000"

/** A translated sentence with one {link} slot: the text before and after, the element in between. */
function withLink(sentence: string, link: ReactNode): ReactNode {
  const [before, after = ""] = sentence.split(LINK_MARK)
  return (
    <>
      {before}
      {link}
      {after}
    </>
  )
}

/*
Report a shared brain or a note that is not yours. The server records the reason, the details, who reported,
what and when, and rate-limits reports (5 an hour). The owner is never told who reported.
The guide it links to is the zekra.dev reporting page (Terms §7–11).
*/
export function ReportDialog({
  targetKind,
  targetId,
  open,
  onOpenChange,
}: {
  targetKind: TargetKind
  targetId: string
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { t, locale } = useTranslations()
  const [reason, setReason] = useState<string>("")
  const [details, setDetails] = useState("")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  function close(o: boolean) {
    onOpenChange(o)
    if (!o)
      setTimeout(() => {
        setReason("")
        setDetails("")
        setError(null)
      }, 200)
  }

  async function submit() {
    if (!reason || busy) return
    setBusy(true)
    setError(null)
    try {
      const r = await moderationApi.report({ targetKind, targetId, reason, details: details.trim() })
      toast.success(t(r.duplicate ? "moderation.dialog.alreadySent" : "moderation.dialog.sent"))
      close(false)
    } catch (err) {
      if (err instanceof ApiError && err.status === 429) setError(t("moderation.dialog.tooMany"))
      else if (err instanceof ApiError && err.status === 403) setError(t("moderation.dialog.own"))
      else setError(err instanceof ApiError ? err.message : t("common.networkError"))
    } finally {
      setBusy(false)
    }
  }

  const guide = (
    <a href={`https://zekra.dev/${locale === "ar" ? "ar" : "en"}/reporting`} target="_blank" rel="noreferrer" className="underline underline-offset-4">
      {t("moderation.dialog.policyLink")}
    </a>
  )

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent data-testid="report-dialog" className="max-h-[92dvh] gap-3 overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t(targetKind === "brain" ? "moderation.dialog.titleBrain" : "moderation.dialog.titleNote")}</DialogTitle>
          <DialogDescription>{t("moderation.dialog.help")}</DialogDescription>
        </DialogHeader>

        <fieldset className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
          <legend className="mb-1.5 text-sm font-medium sm:col-span-2">{t("moderation.dialog.reason")}</legend>
          {REPORT_REASONS.map((r) => (
            <label
              key={r}
              className="flex cursor-pointer items-center gap-2.5 rounded-md border border-border px-3 py-2 text-sm has-[:checked]:border-foreground/60 has-[:checked]:bg-muted/50"
            >
              <input
                type="radio"
                name="report-reason"
                value={r}
                checked={reason === r}
                onChange={() => setReason(r)}
                data-testid={`report-reason-${r}`}
                className="accent-current"
              />
              {t(`moderation.reason.${r}`)}
            </label>
          ))}
        </fieldset>

        <Field>
          <FieldLabel>{t("moderation.dialog.details")}</FieldLabel>
          <Textarea
            value={details}
            maxLength={2000}
            rows={3}
            placeholder={t("moderation.dialog.detailsPlaceholder")}
            onChange={(e) => setDetails(e.target.value)}
            data-testid="report-details"
          />
        </Field>

        <p className="text-xs text-muted-foreground">{withLink(t("moderation.dialog.privacy", { link: LINK_MARK }), guide)}</p>

        {error ? (
          <p role="alert" className="border border-nq-danger/30 bg-nq-danger/10 px-3 py-2 text-xs text-nq-danger">
            {error}
          </p>
        ) : null}

        <DialogFooter>
          <Button variant="ghost" onClick={() => close(false)}>
            {t("common.cancel")}
          </Button>
          <Button variant="primary" disabled={!reason || busy} onClick={() => void submit()} data-testid="report-send">
            <FlagIcon />
            {t("moderation.dialog.send")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** A "Report" button for a brain's header: opens the dialog. */
export function ReportBrainButton({ namespace }: { namespace: string }) {
  const { t } = useTranslations()
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="ghost" onClick={() => setOpen(true)} data-testid="report-brain">
        <FlagIcon />
        {t("moderation.report")}
      </Button>
      <ReportDialog targetKind="brain" targetId={namespace} open={open} onOpenChange={setOpen} />
    </>
  )
}
