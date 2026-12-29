import { beforeEach, describe, expect, it } from 'vitest'
import { isChildModeRestrictedPath, isProjectChildMode, rebasePreviewURL, setBaseURL, setServerProjectChildMode } from './api'

describe('project child mode detection', () => {
  beforeEach(() => {
    setBaseURL('')
    setServerProjectChildMode('')
  })

  it('turns on child mode when the server reports project-child', () => {
    expect(isProjectChildMode()).toBe(false)
    setServerProjectChildMode('project-child')
    expect(isProjectChildMode()).toBe(true)
  })

  it('detects the frame-listener mount /p/{id} as child mode', () => {
    setBaseURL('/p/project-1')
    expect(isProjectChildMode()).toBe(true)
    // The same-origin prefix of the first implementation is gone.
    setBaseURL('/api/v1/projects/project-1/web')
    expect(isProjectChildMode()).toBe(false)
  })

  it('rebases child preview URLs onto the frame proxy', () => {
    const childPreview = 'https://127.0.0.1:43123/preview/tok/index.html?bridge=1#slide-2'
    expect(rebasePreviewURL(childPreview)).toBe(childPreview)

    setBaseURL('/p/project-1')
    expect(rebasePreviewURL(childPreview)).toBe('/p/project-1/preview/tok/index.html?bridge=1#slide-2')
    expect(rebasePreviewURL('https://127.0.0.1:43123/api/v1/sessions')).toBe('https://127.0.0.1:43123/api/v1/sessions')
    expect(rebasePreviewURL('file:///tmp/a.html')).toBe('file:///tmp/a.html')
    expect(rebasePreviewURL(undefined)).toBeUndefined()
  })

  it('marks project-management routes as restricted in child mode', () => {
    expect(isChildModeRestrictedPath('/projects')).toBe(true)
    expect(isChildModeRestrictedPath('/instances')).toBe(true)
    expect(isChildModeRestrictedPath('/settings')).toBe(false)
  })
})
