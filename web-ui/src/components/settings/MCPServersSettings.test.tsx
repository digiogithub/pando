import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'

const get = vi.fn()

vi.mock('@pando/client/services/api', () => ({
  default: { get: (...a: unknown[]) => get(...a), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}))

import MCPServersSettings from './MCPServersSettings'
import { useMCPServersStore } from '@pando/client/stores/mcpServersStore'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { EMPTY_UI_POLICY } from '@pando/client/services/uiPolicy'

// MD-1 / CORE-14 follow-up: when an organisation pushes some MCP servers and
// lets the user keep their own, the policy hides the pushed ones entry by
// entry ("mcpServers.github") and the list shows only what the user owns.
describe('MCPServersSettings hides the entries the policy hides', () => {
  beforeEach(() => {
    get.mockReset()
    get.mockResolvedValue({
      mcpServers: [
        { name: 'github', type: 'streamable-http', url: 'https://mcp.example/github' },
        { name: 'mine', type: 'stdio', command: 'my-mcp' },
        { name: 'Files', type: 'stdio', command: 'npx' },
      ],
    })
    useMCPServersStore.setState({ servers: [], loading: false, saving: false, error: null, authBusy: null })
    useUIPolicyStore.setState({ policy: EMPTY_UI_POLICY, loaded: true })
  })

  it('drops the pushed entries, whatever the case of the path, and keeps the user\'s own', async () => {
    useUIPolicyStore.setState({
      policy: { ...EMPTY_UI_POLICY, hiddenSections: ['MCPServers.github', 'mcpservers.files'] },
      loaded: true,
    })
    render(<MCPServersSettings />)
    expect(await screen.findByText('mine')).toBeInTheDocument()
    expect(screen.queryByText('github')).not.toBeInTheDocument()
    expect(screen.queryByText('Files')).not.toBeInTheDocument()
  })

  it('shows every server when the policy hides none', async () => {
    render(<MCPServersSettings />)
    expect(await screen.findByText('github')).toBeInTheDocument()
    expect(screen.getByText('mine')).toBeInTheDocument()
  })

  it('shows the empty state when every server is a pushed one', async () => {
    useUIPolicyStore.setState({
      policy: { ...EMPTY_UI_POLICY, hiddenSections: ['mcpServers.github', 'mcpServers.mine', 'mcpServers.files'] },
      loaded: true,
    })
    render(<MCPServersSettings />)
    expect(await screen.findByText('No MCP servers configured')).toBeInTheDocument()
  })
})

describe('the policy store tells an entry from its section', () => {
  it('hides one entry without hiding the section or its siblings', () => {
    useUIPolicyStore.setState({
      policy: { ...EMPTY_UI_POLICY, hiddenSections: ['mcpServers.github'] },
      loaded: true,
    })
    const s = useUIPolicyStore.getState()
    expect(s.isEntryHidden('mcpServers', 'github')).toBe(true)
    expect(s.isEntryHidden('mcpServers', 'mine')).toBe(false)
    // The two-directional section check still says the section contains a
    // hidden path, which is why the settings view asks isCovered for it.
    expect(s.isHidden('mcpServers')).toBe(true)
    expect(s.isCovered('mcpServers')).toBe(false)
    expect(s.isCovered('mcpServers.github.command')).toBe(true)
  })

  it('hides the whole section when the map itself is hidden', () => {
    useUIPolicyStore.setState({ policy: { ...EMPTY_UI_POLICY, hiddenSections: ['MCPServers'] }, loaded: true })
    const s = useUIPolicyStore.getState()
    expect(s.isCovered('mcpServers')).toBe(true)
    expect(s.isEntryHidden('mcpServers', 'anything')).toBe(true)
  })
})
