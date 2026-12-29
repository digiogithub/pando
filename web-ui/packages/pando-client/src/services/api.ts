import { localBrowserStorage } from './storage'
import type { ServerInfo } from '../types'

const TOKEN_KEY = 'pando_token'
const CHILD_MODE_RESTRICTED_PATHS = new Set(['/projects', '/instances'])

// Network error handler — registered by serverStore to get immediate notification
// when the server is unreachable (TypeError: Failed to fetch).
let _networkErrorHandler: (() => void) | null = null
export function registerNetworkErrorHandler(cb: () => void): void {
  _networkErrorHandler = cb
}

export function notifyNetworkError(): void {
  _networkErrorHandler?.()
}

// Start-up gate handler — registered by gateStore. A guarded request refused
// while an extension keeps the host closed (CORE-27) answers 403 with the gate
// state; the shell shows the gate screen instead of an error.
let _gateClosedHandler: ((body: string) => boolean) | null = null
export function registerGateClosedHandler(cb: (body: string) => boolean): void {
  _gateClosedHandler = cb
}

/** Thrown for a request the host refused because its start-up gate is closed. */
export class GateClosedError extends Error {
  constructor() {
    super('The start-up gate is closed')
    this.name = 'GateClosedError'
  }
}

// Resolve initial base URL from injected runtime config or dev-mode env var.
// Priority: window.__PANDO_API_BASE__ (injected by backend) > VITE_API_BASE_URL (dev override) > '' (same origin)
function resolveInitialBaseURL(): string {
  if (typeof window !== 'undefined' && window.__PANDO_API_BASE__) {
    return window.__PANDO_API_BASE__
  }
  if (import.meta.env.VITE_API_BASE_URL) {
    return import.meta.env.VITE_API_BASE_URL as string
  }
  return ''
}

// trimTrailingSlashes strips every trailing "/" without a regex: /\/+$/ is
// quadratic on long runs of slashes that are not at the end of the input.
function trimTrailingSlashes(value: string): string {
  let end = value.length
  while (end > 0 && value[end - 1] === '/') end--
  return value.slice(0, end)
}

function normalizeBaseURL(url: string): string {
  const trimmed = url.trim()
  if (!trimmed || trimmed === '/') return ''

  try {
    const parsed = new URL(trimmed)
    const pathname = trimTrailingSlashes(parsed.pathname) || '/'
    return `${parsed.origin}${pathname === '/' ? '' : pathname}`
  } catch {
    return trimTrailingSlashes(trimmed)
  }
}

let baseURL = normalizeBaseURL(resolveInitialBaseURL())
let serverReportedProjectChildMode = false

function getConfiguredBasePath(url: string): string {
  const trimmed = url.trim()
  if (!trimmed) return ''

  try {
    const parsed = new URL(trimmed, 'http://pando.local')
    return (trimTrailingSlashes(parsed.pathname) || '/')
  } catch {
    const normalized = trimmed.startsWith('/') ? trimmed : `/${trimmed}`
    return trimTrailingSlashes(normalized) || '/'
  }
}

export function setBaseURL(url: string): void {
  baseURL = normalizeBaseURL(url)
}

export function getBaseURL(): string {
  return baseURL
}

// A project child is mounted at /p/{id} on the parent's frame listener.
export function isProjectChildMode(): boolean {
  return serverReportedProjectChildMode || /^\/p\/[^/]+$/.test(getConfiguredBasePath(baseURL))
}

/**
 * Maps an absolute design-preview URL a project child reports (it names the
 * child's own loopback port, which the browser cannot reach) onto the API base
 * the UI is served under, so the preview loads through the frame proxy. Outside
 * a project child, or for any other URL, the input is returned unchanged.
 */
export function rebasePreviewURL(url: string | undefined): string | undefined {
  if (!url || !isProjectChildMode()) return url
  try {
    const parsed = new URL(url)
    if (!parsed.pathname.startsWith('/preview/')) return url
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return url
    return resolveAPIURL(`${parsed.pathname}${parsed.search}${parsed.hash}`)
  } catch {
    return url
  }
}

export function setServerProjectChildMode(startupMode: string | null | undefined): void {
  serverReportedProjectChildMode = startupMode === 'project-child'
}

export function isChildModeRestrictedPath(path: string): boolean {
  const normalized = (trimTrailingSlashes(path) || '/')
  return CHILD_MODE_RESTRICTED_PATHS.has(normalized)
}

export async function fetchServerInfo(): Promise<ServerInfo> {
  const response = await fetch(resolveAPIURL('/health'))
  if (!response.ok) {
    throw new Error(`HTTP ${response.status}`)
  }
  const payload = await response.json() as ServerInfo
  setServerProjectChildMode(payload.startup_mode)
  return payload
}

export function resolveAPIURL(path: string): string {
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(path)) {
    return path
  }
  if (!baseURL) {
    return path
  }
  return path.startsWith('/') ? `${baseURL}${path}` : `${baseURL}/${path}`
}

function getToken(): string | null {
  return localBrowserStorage.getItem(TOKEN_KEY)
}

function setToken(token: string): void {
  localBrowserStorage.setItem(TOKEN_KEY, token)
}

function removeToken(): void {
  localBrowserStorage.removeItem(TOKEN_KEY)
}

interface FetchOptions extends RequestInit {
  skipAuth?: boolean
}

// Raised when the server is exposed off-localhost and demands basic-auth
// credentials. Callers show the login dialog instead of wiping the token, which
// would only trigger a reload loop since no token can be obtained without
// credentials in the first place.
export class BasicAuthRequiredError extends Error {
  constructor() {
    super('basic_auth_required')
    this.name = 'BasicAuthRequiredError'
  }
}

async function fetchApi<T>(path: string, options: FetchOptions = {}): Promise<T> {
  const { skipAuth, ...init } = options
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    // Marks the caller as the SPA so the server skips the WWW-Authenticate
    // challenge and the browser's native credential prompt never appears.
    'X-Pando-Client': 'web',
    ...(init.headers as Record<string, string>),
  }

  if (!skipAuth) {
    const token = getToken()
    if (token) {
      headers['X-Pando-Token'] = token
    }
  }

  let response: Response
  try {
    response = await fetch(resolveAPIURL(path), { ...init, headers })
  } catch (err) {
    // Network-level failure (server unreachable) — notify handler immediately
    _networkErrorHandler?.()
    throw err
  }

  if (response.status === 401) {
    if ((await response.clone().text()).includes('basic_auth_required')) {
      throw new BasicAuthRequiredError()
    }
    const hadToken = !!getToken()
    removeToken()
    // Only reload if the user had a token that expired — avoid infinite loop on initial load
    if (hadToken) {
      window.location.reload()
    }
    throw new Error('Unauthorized')
  }

  if (!response.ok) {
    const text = await response.text()
    // 403, never 401: a 401 above means "token expired" and reloads the page.
    if (response.status === 403 && _gateClosedHandler?.(text)) {
      throw new GateClosedError()
    }
    throw new Error(text || `HTTP ${response.status}`)
  }

  const contentType = response.headers.get('Content-Type')
  if (contentType?.includes('application/json')) {
    return response.json() as Promise<T>
  }

  return response.text() as unknown as T
}

export const api = {
  get: <T>(path: string) => fetchApi<T>(path),
  post: <T>(path: string, body: unknown, options: FetchOptions = {}) =>
    fetchApi<T>(path, { ...options, method: 'POST', body: JSON.stringify(body) }),
  patch: <T>(path: string, body: unknown) =>
    fetchApi<T>(path, { method: 'PATCH', body: JSON.stringify(body) }),
  put: <T>(path: string, body: unknown) =>
    fetchApi<T>(path, { method: 'PUT', body: JSON.stringify(body) }),
  delete: <T>(path: string) => fetchApi<T>(path, { method: 'DELETE' }),
  getToken,
  setToken,
  removeToken,
}

export default api
