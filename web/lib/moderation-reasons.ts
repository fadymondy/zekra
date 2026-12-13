/** The rules of the content guidelines (Terms §7), in the order the report dialog lists them. */
export const REPORT_REASONS = [
  "child_safety",
  "intimate_images",
  "violence",
  "hate",
  "harassment",
  "privacy",
  "fraud",
  "malware",
  "copyright",
  "illegal",
  "spam",
  "other",
] as const
export type ReportReason = (typeof REPORT_REASONS)[number]
