import {
  ActivityIcon, AppWindowIcon, BellIcon, BrainIcon, ChartColumnIcon, CircleHelpIcon, DatabaseIcon, DownloadIcon,
  HouseIcon, ImageIcon, KeyRoundIcon, LayoutGridIcon, LinkIcon, LockIcon, NetworkIcon, PlugIcon, PresentationIcon, StickyNoteIcon,
  RocketIcon, SearchIcon, ShieldCheckIcon, ShieldAlertIcon, TypeIcon, UserIcon, UsersIcon, TrashIcon, SettingsIcon,
} from "lucide-react"

import type { NavGroup } from "@/components/shell/app-shell"

// Every signed-in area's sidebar. Labels are dictionary keys; hrefs are locale-relative. The console
// has one main menu, the brain's: Home (every brain's status) sits on top, and outside a brain it
// shows the last active brain.

export function brainNav(namespace: string): NavGroup[] {
  const b = `/b/${encodeURIComponent(namespace)}`
  return [
    {
      items: [
        { href: "/brains", label: "nav.home", icon: HouseIcon, exact: true },
        { href: b, label: "nav.overview", icon: NetworkIcon, exact: true },
        { href: `${b}/notes`, label: "nav.notes", icon: StickyNoteIcon },
        { href: `${b}/media`, label: "nav.media", icon: ImageIcon },
        { href: `${b}/presentations`, label: "nav.presentations", icon: PresentationIcon },
        { href: `${b}/search`, label: "nav.search", icon: SearchIcon },
        { href: `${b}/sources`, label: "nav.sources", icon: PlugIcon },
        { href: `${b}/sessions`, label: "nav.sessions", icon: RocketIcon },
        { href: `${b}/gaps`, label: "nav.gaps", icon: CircleHelpIcon },
        { href: `${b}/activity`, label: "nav.activity", icon: ActivityIcon },
      ],
    },
    {
      label: "nav.settings",
      items: [
        { href: `${b}/settings`, label: "brainSettings.nav", icon: SettingsIcon },
        { href: `${b}/secrets`, label: "nav.secrets", icon: LockIcon },
        { href: `${b}/permissions`, label: "nav.permissions", icon: KeyRoundIcon },
      ],
    },
  ]
}

export const ACCOUNT_NAV: NavGroup[] = [
  { items: [{ href: "/brains", label: "nav.brains", icon: BrainIcon, exact: true }] },
  {
    label: "nav.account",
    items: [
      { href: "/account", label: "nav.profile", icon: UserIcon, exact: true },
      { href: "/account/security", label: "nav.security", icon: ShieldCheckIcon },
      { href: "/account/connections", label: "nav.connections", icon: LinkIcon },
      { href: "/account/apps", label: "nav.connectedApps", icon: AppWindowIcon },
      { href: "/account/notifications", label: "nav.notifications", icon: BellIcon },
      { href: "/account/reading", label: "nav.reading", icon: TypeIcon },
      { href: "/account/export", label: "nav.export", icon: DownloadIcon },
      { href: "/account/moderation", label: "moderation.mine.title", icon: ShieldAlertIcon },
      { href: "/account/delete", label: "nav.deleteAccount", icon: TrashIcon },
    ],
  },
]

export const ADMIN_NAV: NavGroup[] = [
  {
    items: [
      { href: "/admin", label: "nav.adminOverview", icon: LayoutGridIcon, exact: true },
      { href: "/admin/users", label: "nav.users", icon: UsersIcon },
      { href: "/admin/brains", label: "nav.allBrains", icon: DatabaseIcon },
      { href: "/admin/presentations", label: "nav.allPresentations", icon: PresentationIcon },
      { href: "/admin/tokens", label: "nav.tokens", icon: KeyRoundIcon },
      { href: "/moderation", label: "moderation.nav", icon: ShieldAlertIcon },
      { href: "/admin/search", label: "nav.globalSearch", icon: SearchIcon },
      { href: "/admin/activity", label: "nav.systemActivity", icon: ChartColumnIcon },
    ],
  },
  {
    label: "nav.system",
    items: [{ href: "/admin/settings", label: "nav.settings", icon: SettingsIcon }],
  },
  { label: "nav.you", items: [{ href: "/brains", label: "nav.backToBrains", icon: BrainIcon, exact: true }] },
]

/** The moderators' own area: the queue, and back to the brains. Admins reach it from their menu too. */
export const MODERATION_NAV: NavGroup[] = [
  { items: [{ href: "/moderation", label: "moderation.nav", icon: ShieldAlertIcon, exact: true }] },
  { label: "nav.you", items: [{ href: "/brains", label: "nav.backToBrains", icon: BrainIcon, exact: true }] },
]
