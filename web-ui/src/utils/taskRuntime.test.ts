import { describe, expect, it } from 'vitest'
import { requestedIfDifferent, taskDisplayModel, taskDisplayPersona } from './taskRuntime'

describe('taskRuntime', () => {
  it('prefers the effective model and persona', () => {
    const task = { model: 'claude-x', persona: 'coder', effective_model: 'anthropic.claude-x', effective_persona: 'reviewer' }
    expect(taskDisplayModel(task)).toBe('anthropic.claude-x')
    expect(taskDisplayPersona(task)).toBe('reviewer')
  })

  it('falls back to the requested values', () => {
    expect(taskDisplayModel({ model: 'gpt-x' })).toBe('gpt-x')
    expect(taskDisplayPersona({ model: '', persona: 'coder' })).toBe('coder')
    expect(taskDisplayPersona({ model: '' })).toBe('')
  })

  it('notes the requested value only when it differs', () => {
    expect(requestedIfDifferent('a', 'b')).toBe('b')
    expect(requestedIfDifferent('a', 'a')).toBe('')
    expect(requestedIfDifferent('a', '')).toBe('')
    expect(requestedIfDifferent('a', undefined)).toBe('')
  })
})
