import { useCallback, useEffect, useState } from 'react'
import api from '@pando/client/services/api'
import { Button, Card, Input, Switch } from '@/components/ui'
import { useUnsavedChangesGuard } from './unsavedChanges'

/** Body of GET/PUT /api/v1/config/native-server-tools. */
export interface NativeServerToolsConfig {
  webSearch: boolean
  webFetch: boolean
  maxUses: number
  allowedDomains: string[]
  blockedDomains: string[]
  agentOverrides?: string[]
}

const EMPTY: NativeServerToolsConfig = { webSearch: false, webFetch: false, maxUses: 0, allowedDomains: [], blockedDomains: [] }

function splitList(value: string): string[] {
  return value.split(',').map((s) => s.trim()).filter(Boolean)
}

function sameConfig(a: NativeServerToolsConfig, b: NativeServerToolsConfig): boolean {
  return (
    a.webSearch === b.webSearch &&
    a.webFetch === b.webFetch &&
    a.maxUses === b.maxUses &&
    a.allowedDomains.join(',') === b.allowedDomains.join(',') &&
    a.blockedDomains.join(',') === b.blockedDomains.join(',')
  )
}

/**
 * Provider-native ("server") web tools: the model provider runs web search /
 * web fetch itself and bills them. Off by default; nothing is sent to the
 * provider's tools unless switched on here.
 */
export default function NativeServerToolsSettings() {
  const [saved, setSaved] = useState<NativeServerToolsConfig>(EMPTY)
  const [draft, setDraft] = useState<NativeServerToolsConfig>(EMPTY)
  const [allowedText, setAllowedText] = useState('')
  const [blockedText, setBlockedText] = useState('')
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const apply = useCallback((cfg: NativeServerToolsConfig) => {
    const clean = { ...EMPTY, ...cfg, allowedDomains: cfg.allowedDomains ?? [], blockedDomains: cfg.blockedDomains ?? [] }
    setSaved(clean)
    setDraft(clean)
    setAllowedText(clean.allowedDomains.join(', '))
    setBlockedText(clean.blockedDomains.join(', '))
  }, [])

  useEffect(() => {
    api.get<NativeServerToolsConfig>('/api/v1/config/native-server-tools')
      .then(apply)
      .catch((e) => setError(e instanceof Error ? e.message : 'Failed to load native web tools'))
      .finally(() => setLoading(false))
  }, [apply])

  const current: NativeServerToolsConfig = { ...draft, allowedDomains: splitList(allowedText), blockedDomains: splitList(blockedText) }
  const dirty = !sameConfig(current, saved)
  const bothLists = current.allowedDomains.length > 0 && current.blockedDomains.length > 0

  const save = async (): Promise<boolean> => {
    if (bothLists) {
      setError('Set allowed domains or blocked domains, not both.')
      return false
    }
    setSaving(true)
    setError(null)
    try {
      const body = {
        webSearch: current.webSearch,
        webFetch: current.webFetch,
        maxUses: current.maxUses,
        allowedDomains: current.allowedDomains,
        blockedDomains: current.blockedDomains,
      }
      apply(await api.put<NativeServerToolsConfig>('/api/v1/config/native-server-tools', body))
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Failed to save native web tools')
      return false
    } finally {
      setSaving(false)
    }
  }
  const discard = () => apply(saved)

  useUnsavedChangesGuard({ id: 'native-server-tools', dirty, save, discard, label: 'Provider-native web tools' })

  if (loading) {
    return <div className="settings-loading">Loading native web tools…</div>
  }

  const anyOn = draft.webSearch || draft.webFetch

  return (
    <section className="mt-8" aria-labelledby="native-server-tools-title">
      <header className="settings-page-header">
        <h2 id="native-server-tools-title" className="settings-page-title">Provider-native web tools</h2>
        <p className="settings-page-description">
          Lets the model use its provider&apos;s own web search and web fetch. These are <strong>paid provider tools</strong>,
          billed by the provider on top of tokens (Anthropic web search: $10 per 1,000 searches; OpenAI Responses web
          search is billed per call). Off by default: nothing is sent to them unless you switch them on here.
        </p>
        <p className="settings-page-description">
          While native web search is on, Pando&apos;s own <code>web_search</code> is hidden for Anthropic Claude models
          (first-party API) and OpenAI Responses models, so the model does not search twice. <code>fetch</code> stays available.
        </p>
      </header>

      <Card padding="none">
        <div className="flex flex-col gap-4 p-4">
          <div className="flex items-center gap-3">
            <Switch id="native-web-search" checked={draft.webSearch} onCheckedChange={(v) => setDraft({ ...draft, webSearch: v })} />
            <label htmlFor="native-web-search" className="cursor-pointer">
              <div className="text-sm font-medium text-fg">Native web search</div>
              <div className="text-xs text-muted">Anthropic Claude 4.x/5.x and OpenAI Responses models</div>
            </label>
          </div>
          <div className="flex items-center gap-3">
            <Switch id="native-web-fetch" checked={draft.webFetch} onCheckedChange={(v) => setDraft({ ...draft, webFetch: v })} />
            <label htmlFor="native-web-fetch" className="cursor-pointer">
              <div className="text-sm font-medium text-fg">Native web fetch</div>
              <div className="text-xs text-muted">Anthropic only; fetches URLs already present in the conversation</div>
            </label>
          </div>

          {anyOn && (
            <>
              <div className="settings-field">
                <label className="settings-field-label" htmlFor="native-max-uses">Max uses per request (0 = provider default)</label>
                <Input
                  id="native-max-uses"
                  type="number"
                  min={0}
                  value={draft.maxUses}
                  onChange={(e) => setDraft({ ...draft, maxUses: Math.max(0, parseInt(e.target.value, 10) || 0) })}
                />
              </div>
              <div className="settings-field">
                <label className="settings-field-label" htmlFor="native-allowed">Allowed domains (comma-separated, empty = any)</label>
                <Input id="native-allowed" placeholder="e.g. docs.python.org, go.dev" value={allowedText} onChange={(e) => setAllowedText(e.target.value)} />
              </div>
              <div className="settings-field">
                <label className="settings-field-label" htmlFor="native-blocked">Blocked domains (comma-separated)</label>
                <Input id="native-blocked" placeholder="e.g. example.com" value={blockedText} onChange={(e) => setBlockedText(e.target.value)} />
              </div>
              {bothLists && <p className="text-xs text-warning m-0">Use allowed domains or blocked domains, not both.</p>}
            </>
          )}

          {(saved.agentOverrides?.length ?? 0) > 0 && (
            <p className="text-xs text-muted m-0">
              These agents have their own <code>nativeServerTools</code> block, which replaces this one for them:{' '}
              {saved.agentOverrides?.join(', ')}
            </p>
          )}
        </div>
      </Card>

      {error && <div className="settings-banner settings-banner--danger mt-4" role="alert">{error}</div>}

      <div className="settings-actions">
        <Button variant="primary" onClick={() => void save()} disabled={!dirty || saving || bothLists} loading={saving}>
          {saving ? 'Saving…' : 'Save'}
        </Button>
        <Button variant="secondary" onClick={discard} disabled={!dirty}>
          Reset
        </Button>
      </div>
    </section>
  )
}
