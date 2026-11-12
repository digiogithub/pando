import { describe, expect, it } from 'vitest'
import { routeHidden, pathsOverlap } from './uiPolicy'

// CORE-14: hidden routes cover themselves and what is beneath them, matched
// the way the host matches them.
describe('routeHidden', () => {
  const hidden = ['orchestrator', '/ext/memory/']

  it('hides a route and the routes beneath it', () => {
    expect(routeHidden(hidden, '/orchestrator')).toBe(true)
    expect(routeHidden(hidden, '/Orchestrator/42')).toBe(true)
    expect(routeHidden(hidden, '/ext/memory')).toBe(true)
  })

  it('does not hide a parent, a sibling or the root', () => {
    expect(routeHidden(hidden, '/ext')).toBe(false)
    expect(routeHidden(hidden, '/ext/other')).toBe(false)
    expect(routeHidden(hidden, '/orchestratorx')).toBe(false)
    expect(routeHidden(hidden, '/')).toBe(false)
    expect(routeHidden([], '/logs')).toBe(false)
  })

  it('keeps section matching two-directional as before', () => {
    expect(pathsOverlap('mcpServers', 'mcpServers.github')).toBe(true)
    expect(pathsOverlap('mcpServers.github', 'mcpServers')).toBe(true)
  })
})
