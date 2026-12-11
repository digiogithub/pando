import { describe, expect, it } from 'vitest'
import { mapMessage } from './mappers'

const raw = (role: 'user' | 'assistant', text: string) => ({
  ID: 'm1',
  SessionID: 's1',
  Role: role,
  Parts: [{ text }],
  CreatedAt: 1,
})

describe('mapMessage system-update', () => {
  it('flags user-role harness notices', () => {
    const m = mapMessage(raw('user', '<system-update>\nmode changed\n</system-update>'))
    expect(m.systemUpdate).toBe(true)
  })
  it('does not flag normal user or assistant messages', () => {
    expect(mapMessage(raw('user', 'hello')).systemUpdate).toBeUndefined()
    expect(mapMessage(raw('assistant', '<system-update>x</system-update>')).systemUpdate).toBeUndefined()
    expect(mapMessage(raw('user', '<system-update> is a tag I typed')).systemUpdate).toBeUndefined()
  })
})
