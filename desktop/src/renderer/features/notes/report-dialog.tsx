import { useState } from "react";
import { Flag } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";

import { ApiError, request } from "../../lib/api";
import { bridge } from "../../lib/bridge";
import { useI18n, type TKey } from "../../lib/i18n";
import { toast } from "../../shell/toast";

/** The rules of the content guidelines (Terms §7), in the order the dialog lists them. */
export const REPORT_REASONS = [
  "child_safety", "intimate_images", "violence", "hate", "harassment", "privacy", "fraud", "malware", "copyright", "illegal", "spam", "other",
] as const;

export type ReportTarget = { kind: "note" | "brain"; id: string };

/** POST /api/reports: reason, details, reporter (the session), target and time are recorded; 5 an hour per reporter. */
export function sendReport(token: string, target: ReportTarget, reason: string, details: string) {
  return request<{ id: string; duplicate?: boolean }>("/api/reports", {
    method: "POST",
    token,
    json: { targetKind: target.kind, targetId: target.id, reason, details },
  });
}

/*
Report a shared brain or a note that is not yours (the note's "…" menu, a brain's context menu). The owner is never
told who reported. The guide opens the zekra.dev reporting page in the system browser.
*/
export function ReportDialog({ target, token, onOpenChange }: {
  target: ReportTarget | null;
  token: string;
  onOpenChange: (open: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const [reason, setReason] = useState("");
  const [details, setDetails] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function close() {
    setReason("");
    setDetails("");
    setError(null);
    onOpenChange(false);
  }

  async function submit() {
    if (!target || !reason || busy) return;
    setBusy(true);
    setError(null);
    try {
      const r = await sendReport(token, target, reason, details.trim());
      toast.success(t(r.duplicate ? "mod.already" : "mod.sent"));
      close();
    } catch (e) {
      if (e instanceof ApiError && e.status === 429) setError(t("mod.tooMany"));
      else if (e instanceof ApiError && e.status === 403) setError(t("mod.own"));
      else setError(t("mod.failed"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={!!target} onOpenChange={(o) => !o && close()}>
      <DialogContent className="max-h-[92vh] max-w-[520px] overflow-y-auto" data-testid="report-dialog">
        <DialogHeader>
          <DialogTitle className="text-[14px] font-semibold">{t(target?.kind === "brain" ? "mod.title.brain" : "mod.title.note")}</DialogTitle>
          <DialogDescription className="text-[13px]">{t("mod.help")}</DialogDescription>
        </DialogHeader>
        <fieldset className="grid grid-cols-2 gap-1">
          <legend className="col-span-2 mb-1 text-[13px] font-medium">{t("mod.reason")}</legend>
          {REPORT_REASONS.map((r) => (
            <label key={r} className="flex cursor-pointer items-center gap-2 rounded-md border border-border px-2.5 py-1.5 text-[13px] has-[:checked]:border-foreground/60 has-[:checked]:bg-muted/50">
              <input type="radio" name="report-reason" value={r} checked={reason === r} onChange={() => setReason(r)} data-testid={`report-reason-${r}`} />
              {t(`mod.reason.${r}` as TKey)}
            </label>
          ))}
        </fieldset>
        <label className="flex flex-col gap-1 text-[13px]">
          <span className="font-medium">{t("mod.details")}</span>
          <Textarea rows={3} maxLength={2000} value={details} placeholder={t("mod.detailsHint")} onChange={(e) => setDetails(e.target.value)} />
        </label>
        <button
          type="button"
          className="self-start text-[12.5px] text-muted-foreground underline underline-offset-4 hover:text-foreground"
          onClick={() => void bridge().openExternal?.(`https://zekra.dev/${locale === "ar" ? "ar" : "en"}/reporting`)}
        >
          {t("mod.guide")}
        </button>
        {error ? <p role="alert" className="rounded-md bg-destructive/10 px-2.5 py-1.5 text-[12.5px] text-destructive">{error}</p> : null}
        <DialogFooter>
          <Button variant="ghost" onClick={close}>{t("action.cancel")}</Button>
          <Button disabled={!reason || busy} onClick={() => void submit()} data-testid="report-send">
            <Flag />
            {t("mod.send")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
