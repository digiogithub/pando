import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, waitFor } from '@testing-library/react'
import { RouterProvider, createMemoryRouter } from 'react-router-dom'

const { client } = vi.hoisted(() => {
  const noop = async () => ({})
  return { client: { get: noop, put: noop, post: noop, delete: noop, getToken: () => '' } }
})
vi.mock('@pando/client/services/api', () => ({
  default: client,
  api: client,
  getBaseURL: () => '',
}))
vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
}))
vi.mock('@pando/client/stores/configEventsStore', () => ({
  useConfigEventsStore: () => ({ connect: () => {}, disconnect: () => {} }),
}))
// Only the navigation is under test: every panel is a stub.
// Only the navigation is under test: every panel is a stub.
vi.mock('./GeneralSettings', () => ({ default: () => <div /> }))
vi.mock('./AppearanceSettings', () => ({ default: () => <div /> }))
vi.mock('./ProviderAccountsSettings', () => ({ default: () => <div /> }))
vi.mock('./AgentsSettings', () => ({ default: () => <div /> }))
vi.mock('./ModelAutoModeSettings', () => ({ default: () => <div /> }))
vi.mock('./DecisionModelSettings', () => ({ default: () => <div /> }))
vi.mock('./MCPServersSettings', () => ({ default: () => <div /> }))
vi.mock('./MCPGatewaySettings', () => ({ default: () => <div /> }))
vi.mock('./LSPSettings', () => ({ default: () => <div /> }))
vi.mock('./InternalToolsSettings', () => ({ default: () => <div /> }))
vi.mock('./ContainerRuntimeSettings', () => ({ default: () => <div /> }))
vi.mock('./SandboxSettings', () => ({ default: () => <div /> }))
vi.mock('./BashSettings', () => ({ default: () => <div /> }))
vi.mock('./TokenOptimizationSettings', () => ({ default: () => <div /> }))
vi.mock('./SkillsSettings', () => ({ default: () => <div /> }))
vi.mock('./LuaSettings', () => ({ default: () => <div /> }))
vi.mock('./EvaluatorSettings', () => ({ default: () => <div /> }))
vi.mock('./MesnadaSettings', () => ({ default: () => <div /> }))
vi.mock('./RemembrancesSettings', () => ({ default: () => <div /> }))
vi.mock('./SnapshotsSettings', () => ({ default: () => <div /> }))
vi.mock('./DesignSystemSettings', () => ({ default: () => <div /> }))
vi.mock('./APIServerSettings', () => ({ default: () => <div /> }))
vi.mock('./WebUIAccessSettings', () => ({ default: () => <div /> }))

import SettingsView from './SettingsView'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { EMPTY_UI_POLICY } from '@pando/client/services/uiPolicy'

// The settings paths the Essential profile hides, as the alchemai-sdk defines
// them (wire/config/uiprofile.go UIProfileHiddenSections).
const ESSENTIAL_HIDDEN = [
  'providerAccounts', 'agents', 'modelAutoMode', 'decisionModel', 'mcpGateway', 'lsp', 'internalTools',
  'container', 'sandbox', 'bash', 'tokenOptimization', 'skills', 'designSystem', 'lua', 'evaluator',
  'mesnada', 'snapshots', 'server',
]

// SettingsView blocks navigation while edits are unsaved, which needs a data router.
function renderView() {
  const router = createMemoryRouter([{ path: '/', element: <SettingsView /> }])
  return render(<RouterProvider router={router} />)
}

function navLabels(container: HTMLElement) {
  return Array.from(container.querySelectorAll('.settings-nav-item-label')).map((e) => e.textContent)
}

beforeEach(() => {
  // jsdom has no matchMedia; the view asks it for the mobile breakpoint.
  window.matchMedia = ((q: string) => ({
    matches: false, media: q, addEventListener: () => {}, removeEventListener: () => {},
    addListener: () => {}, removeListener: () => {}, onchange: null, dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia
  useUIPolicyStore.setState({ policy: EMPTY_UI_POLICY, loaded: true, load: async () => {} })
})

describe('Essential UI profile (MD-8)', () => {
  it('leaves Account, Appearance, Memory and Personal tools as the only sections', async () => {
    useUIPolicyStore.setState({ policy: { ...EMPTY_UI_POLICY, hiddenSections: ESSENTIAL_HIDDEN }, loaded: true, load: async () => {} })
    const { container } = renderView()
    await waitFor(() => expect(navLabels(container).length).toBeGreaterThan(0))
    expect(navLabels(container)).toEqual([
      'settings.categories.general',
      'settings.categories.appearance',
      'settings.categories.mcpServers',
      'settings.categories.remembrances',
    ])
  })

  it('drops Personal tools when the MCP domain hides the server list', async () => {
    useUIPolicyStore.setState({
      policy: { ...EMPTY_UI_POLICY, hiddenSections: [...ESSENTIAL_HIDDEN, 'MCPServers'] },
      loaded: true, load: async () => {},
    })
    const { container } = renderView()
    await waitFor(() => expect(navLabels(container).length).toBeGreaterThan(0))
    expect(navLabels(container)).not.toContain('settings.categories.mcpServers')
  })

  it('shows every section again for an empty policy (Full)', async () => {
    const { container } = renderView()
    await waitFor(() => expect(navLabels(container).length).toBeGreaterThan(0))
    expect(navLabels(container).length).toBeGreaterThan(15)
  })
})
