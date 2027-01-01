"use client"

import { useEffect } from "react"
import { Button } from "@fadymondy/nasaq/web"
import { TriangleAlertIcon } from "lucide-react"

import { useTranslations } from "@/lib/i18n"

// A render error in one page lands here, inside the persistent shell (sidebar, header), so the
// other pages stay reachable instead of the whole app going blank.
export default function PageError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  const { t } = useTranslations()
  useEffect(() => {
    console.error("page error", error.digest ?? "", error.message)
  }, [error])
  return (
    <div className="p-4 sm:p-6">
      <div role="alert" className="flex flex-col items-start gap-3 rounded-xl border border-nq-danger/30 px-4 py-4 text-sm">
        <div className="flex items-start gap-3">
          <TriangleAlertIcon className="mt-0.5 size-4 shrink-0 text-nq-danger" />
          <p className="text-nq-danger-text">{t("common.pageError")}</p>
        </div>
        <Button variant="ghost" size="sm" onClick={reset}>
          {t("common.retry")}
        </Button>
      </div>
    </div>
  )
}
