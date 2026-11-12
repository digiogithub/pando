import api from './api'

/**
 * The settings policy declared by the compiled-in extensions.
 *
 * A standalone Pando returns empty lists and no banner, which is the shape the
 * shell already renders. When an extension declares a policy, whole sections
 * stop being this host's business and others are shown without being editable.
 *
 * Sections are dotted configuration paths ("providerAccounts",
 * "internalTools.braveApiKey"), matched the way the backend matches them: a
 * path covers itself and everything under it, segment by segment and
 * case-insensitively.
 *
 * Hiding is presentation only. The backend refuses writes to the same paths, so
 * a client that ignores this policy still cannot change them.
 */
export interface UIPolicyBanner {
  text: string
  link: string
}

export interface UIPolicy {
  hiddenSections: string[]
  readOnlySections: string[]
  readOnlyLabel: string
  banner: UIPolicyBanner
  /**
   * Pages not to offer, as UI paths without the leading slash
   * ("orchestrator", "ext/<panel id>"). See routeHidden.
   */
  hiddenRoutes: string[]
}

/** The policy an unextended host has: no restriction at all. */
export const EMPTY_UI_POLICY: UIPolicy = {
  hiddenSections: [],
  readOnlySections: [],
  readOnlyLabel: '',
  banner: { text: '', link: '' },
  hiddenRoutes: [],
}

/**
 * Fetches the policy. Errors are the caller's to handle: a failure here must
 * never stop the settings from rendering, and the safe fallback is the empty
 * policy, since the backend enforces the restriction regardless.
 */
export async function fetchUIPolicy(): Promise<UIPolicy> {
  const res = await api.get<Partial<UIPolicy>>('/api/v1/config/ui-policy')
  return {
    hiddenSections: res.hiddenSections ?? [],
    readOnlySections: res.readOnlySections ?? [],
    readOnlyLabel: res.readOnlyLabel ?? '',
    banner: { text: res.banner?.text ?? '', link: res.banner?.link ?? '' },
    hiddenRoutes: res.hiddenRoutes ?? [],
  }
}

/**
 * Reports whether a route ("/logs", "orchestrator/42") is covered by one of
 * the hidden routes: equal to it or beneath it, segment by segment and
 * case-insensitively. Kept in step with UIPolicy.IsRouteHidden in
 * internal/extensions. Unlike pathsOverlap it is one-directional: hiding
 * "ext/memory" does not hide "ext".
 */
export function routeHidden(hidden: string[], route: string): boolean {
  const target = route.split('/').map((s) => s.trim()).filter(Boolean)
  if (target.length === 0) return false
  return hidden.some((h) => {
    const segs = h.split('/').map((s) => s.trim()).filter(Boolean)
    if (segs.length === 0 || segs.length > target.length) return false
    return segs.every((seg, i) => seg.toLowerCase() === target[i].toLowerCase())
  })
}

/**
 * Reports whether one dotted path covers another, comparing whole segments
 * case-insensitively in both directions. Kept in step with PathsOverlap in
 * internal/config: "mcpServers" covers "mcpServers.github.command", and asking
 * about "mcpServers" when "mcpServers.github" is restricted also matches,
 * because the section contains a restricted path.
 */
export function pathsOverlap(a: string, b: string): boolean {
  const left = a.trim().split('.').filter(Boolean)
  const right = b.trim().split('.').filter(Boolean)
  if (left.length === 0 || right.length === 0) return false
  const shorter = left.length < right.length ? left : right
  const longer = left.length < right.length ? right : left
  return shorter.every((seg, i) => seg.toLowerCase() === longer[i].toLowerCase())
}

/**
 * Reports whether one of the hidden paths covers a path: equal to it or an
 * ancestor of it, segment by segment and case-insensitively. Unlike
 * pathsOverlap it is one-directional, which is what an entry of a map needs:
 * hiding "mcpServers.github" hides that entry, and must not hide the whole
 * "mcpServers" section the user's own entries still live in.
 */
export function pathCovered(hidden: string[], path: string): boolean {
  const target = path.trim().split('.').filter(Boolean)
  if (target.length === 0) return false
  return hidden.some((h) => {
    const segs = h.trim().split('.').filter(Boolean)
    if (segs.length === 0 || segs.length > target.length) return false
    return segs.every((seg, i) => seg.toLowerCase() === target[i].toLowerCase())
  })
}
