"use client"

// Reporting and moderation: the client of plugins/brain/internal/brain/moderation.go.
//   POST /api/reports                          a member reports a brain or a note that is not theirs
//   GET  /api/moderation/reports               the queue (moderators and admins)
//   POST /api/moderation/reports/{id}/resolve  {action: disable | remove | dismiss, note}
//   POST /api/moderation/restore               {targetKind, targetId, note}
//   GET  /api/moderation/audit                 every step, newest first
//   GET  /api/me/moderation                    what happened to MY content, and where to appeal
import useSWR from "swr"

import { api } from "@/lib/api"
import type { User } from "@/lib/queries"

export { REPORT_REASONS, type ReportReason } from "@/lib/moderation-reasons"
export type TargetKind = "brain" | "note"
export type ReportAction = "disable" | "remove" | "dismiss"

export type ReportTarget = {
  title: string
  body?: string
  owner?: string
  moderation?: "" | "disabled" | "removed"
  link?: string
  exists: boolean
  notes?: number
}

export type Report = {
  id: string
  targetKind: TargetKind
  targetId: string
  namespace: string
  reporter: string
  reason: string
  details?: string
  status: "open" | "dismissed" | "disabled" | "removed" | string
  createdAt: string
  resolvedAt?: string
  resolvedBy?: string
  resolutionNote?: string
  duplicate?: boolean
  target?: ReportTarget
}

export type AuditRow = {
  id: number
  at: string
  actor: string
  action: string
  targetKind: TargetKind
  targetId: string
  namespace: string
  reportId?: string
  note?: string
}

export type MyModeration = {
  notes: { id: string; namespace: string; title: string; status: "disabled" | "removed"; at: string }[]
  brains: { namespace: string; status: "disabled" | "removed"; at: string }[]
  appealEmail: string
}

export const moderationApi = {
  report: (body: { targetKind: TargetKind; targetId: string; reason: string; details?: string }) =>
    api<Report>("/api/reports", { json: body }),
  resolve: (id: string, action: ReportAction, note?: string) =>
    api<{ report: Report }>(`/api/moderation/reports/${encodeURIComponent(id)}/resolve`, { json: { action, note: note ?? "" } }),
  restore: (targetKind: TargetKind, targetId: string, note?: string) =>
    api<{ restored: boolean }>("/api/moderation/restore", { json: { targetKind, targetId, note: note ?? "" } }),
}

export function useReports(status: string) {
  return useSWR<{ reports: Report[] }>(`/api/moderation/reports?status=${encodeURIComponent(status)}&limit=100`, (k: string) => api(k), {
    revalidateOnFocus: false,
  })
}

export function useModerationAudit(enabled: boolean) {
  return useSWR<{ audit: AuditRow[] }>(enabled ? "/api/moderation/audit" : null, (k: string) => api(k), { revalidateOnFocus: false })
}

export function useMyModeration() {
  return useSWR<MyModeration>("/api/me/moderation", (k: string) => api(k), { revalidateOnFocus: false })
}

/** Moderators work the queue; admins and owners can too (the API enforces it). */
export function isModerator(user: User | null | undefined): boolean {
  return !!user?.roles?.some((r) => r === "moderator" || r === "admin" || r === "owner")
}

type MyBrain = { namespace: string; role: string; canWrite: boolean; moderation?: string }

/** My role in a brain (owner | admin | editor | viewer) and whether a moderator disabled it. Undefined while loading. */
export function useMyBrainRole(namespace: string): { role?: string; moderation?: string } {
  const q = useSWR<{ brains: MyBrain[] }>("/api/brain/mine", (k: string) => api(k), { revalidateOnFocus: false })
  const mine = q.data?.brains?.find((b) => b.namespace === namespace)
  return { role: mine?.role, moderation: mine?.moderation }
}
