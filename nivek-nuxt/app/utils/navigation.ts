// Framework-free navigation config shared by the layout shell
// (layouts/default.vue), the site nav (components/Navigation.vue) and the
// dashboard (pages/index.vue). Kept out of Nuxt so `node --test` can cover it.

export type NavLink = {
  to: string
  label: string
}

export type NavContext = {
  signedIn: boolean
  overlayAccess: boolean
}

// Site-wide links, in display order. Home reads "Dashboard" once signed in,
// because / renders the dashboard for an authenticated user.
export function siteNavLinks(ctx: NavContext): NavLink[] {
  const links: NavLink[] = [
    { to: '/', label: ctx.signedIn ? 'Dashboard' : 'Home' },
    { to: '/commands', label: 'Commands' },
    { to: '/df', label: 'DF Dashboard' },
  ]
  if (ctx.signedIn && ctx.overlayAccess) links.push({ to: '/overlay', label: 'Overlay' })
  links.push({ to: '/devlog', label: 'Devlog' })
  return links
}

// Whether a nav link is the current page. `/` only matches exactly; other
// links also match their sub-pages (/df/help keeps "DF Dashboard" current).
export function isNavLinkActive(currentPath: string, linkTo: string): boolean {
  const path = normalizePath(currentPath)
  const to = normalizePath(linkTo)
  if (to === '/') return path === '/'
  return path === to || path.startsWith(`${to}/`)
}

function normalizePath(p: string): string {
  const bare = (p.split(/[?#]/)[0] ?? '').trim() || '/'
  return bare.length > 1 ? bare.replace(/\/+$/, '') || '/' : bare
}

// Routes that opt out of the shell's reading-width cap: the DF map and its
// sub-pages, which are laid out to fill the window.
export function isFullWidthRoute(path: string): boolean {
  return isNavLinkActive(path, '/df')
}

// Top-bar title for a route.
export function pageTitleFor(path: string, signedIn: boolean): string {
  if (isNavLinkActive(path, '/commands')) return 'Commands'
  if (isNavLinkActive(path, '/df')) return 'DF Dashboard'
  if (isNavLinkActive(path, '/overlay')) return 'Overlay'
  if (isNavLinkActive(path, '/devlog')) return 'Devlog'
  if (isNavLinkActive(path, '/auth')) return 'Signing in…'
  return signedIn ? 'Dashboard' : 'Home'
}

// Dashboard settings panels, in sidebar order. The id is the selection key
// used by useDashPanels; pages/index.vue renders one component per id.
export const DASH_PANELS = [
  { id: 'autoshout', label: 'AutoShout', summary: 'Automatic shoutouts for your regulars.' },
  { id: 'fishing', label: 'Fishing', summary: 'Fishing scores in and out of your chat.' },
  { id: 'dad', label: 'Dad', summary: 'Your channel’s !dad replies.' },
  {
    id: 'promo',
    label: 'Recurring Messages',
    summary: 'Timed messages posted while you’re live.',
  },
  { id: 'stalk', label: 'Stalk', summary: 'Pick the chatter !stalk quotes.' },
  { id: 'goal', label: 'Bits Goal', summary: 'Run a bits goal with a live progress bar.' },
  {
    id: 'currency',
    label: 'Currency & Slots',
    summary: 'Your channel currency, slots and roulette.',
  },
  { id: 'customcmd', label: 'Custom Commands', summary: 'Your own chat commands and replies.' },
  {
    id: 'cmdsettings',
    label: 'Command Settings',
    summary: 'Enable, restrict or slow down built-in commands.',
  },
] as const

export type DashPanelId = (typeof DASH_PANELS)[number]['id']
export type DashPanel = DashPanelId | null

export function dashPanelLabel(id: DashPanel): string | null {
  if (id === null) return null
  return DASH_PANELS.find((p) => p.id === id)?.label ?? null
}
