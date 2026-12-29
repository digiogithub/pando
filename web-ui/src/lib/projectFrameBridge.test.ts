import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  createProjectChildBridge,
  createProjectFrameParentBridge,
  projectFrameOrigin,
  readInjectedParentOrigin,
} from './projectFrameBridge'

// Project frames live on the frame listener, a different origin than the
// parent WebUI (PANDO-US-0116). In these tests the jsdom window plays both
// roles in turn, so the "other side" is always an explicit origin.
const FRAME_ORIGIN = 'https://127.0.0.1:41234'
const PARENT_ORIGIN = 'https://127.0.0.1:8765'

function dispatch(origin: string, source: MessageEventSource | null, data: unknown) {
  window.dispatchEvent(new MessageEvent('message', { origin, source, data }))
}

describe('projectFrameBridge', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('accepts child messages only from the frame origin and a known frame', () => {
    const frameSource = { postMessage: vi.fn() } as unknown as MessageEventSource
    const parentTarget = {
      projectId: 'proj-1',
      origin: FRAME_ORIGIN,
      source: frameSource,
      postMessage: vi.fn(),
    }
    const onTitle = vi.fn()
    const onBusy = vi.fn()
    const onNotification = vi.fn()
    const onShortcut = vi.fn()

    const bridge = createProjectFrameParentBridge({
      getTargetBySource: (source) => (source === frameSource ? parentTarget : null),
      getTargetByProjectId: () => null,
      onTitle,
      onBusy,
      onNotification,
      onShortcut,
    })

    // Another site, the parent's own origin (a same-origin frame would be able
    // to script the parent) and an unknown window are all ignored.
    dispatch('https://example.invalid', frameSource, { type: 'pando:title', title: 'Ignored' })
    dispatch(window.location.origin, frameSource, { type: 'pando:title', title: 'Ignored' })
    dispatch(FRAME_ORIGIN, window, { type: 'pando:title', title: 'Ignored' })
    // Right origin and source but an invalid payload.
    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:title', title: 42 })
    expect(onTitle).not.toHaveBeenCalled()

    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:title', title: 'Child session' })
    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:busy', busy: true })
    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:notification', level: 'warning', message: 'Heads up' })
    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:shortcut', key: 'p', ctrl: true, alt: false, shift: false, meta: false })

    expect(onTitle).toHaveBeenCalledWith('proj-1', 'Child session')
    expect(onBusy).toHaveBeenCalledWith('proj-1', true)
    expect(onNotification).toHaveBeenCalledWith('proj-1', 'warning', 'Heads up')
    expect(onShortcut).toHaveBeenCalledWith('proj-1', {
      key: 'p',
      ctrl: true,
      alt: false,
      shift: false,
      meta: false,
    })

    bridge.dispose()
  })

  it('ignores a frame whose origin is not known yet', () => {
    const frameSource = { postMessage: vi.fn() } as unknown as MessageEventSource
    const onTitle = vi.fn()
    const bridge = createProjectFrameParentBridge({
      getTargetBySource: () => ({ projectId: 'proj-1', origin: '', source: frameSource, postMessage: vi.fn() }),
      getTargetByProjectId: () => null,
      onTitle,
      onBusy: vi.fn(),
      onNotification: vi.fn(),
      onShortcut: vi.fn(),
    })
    dispatch('', frameSource, { type: 'pando:title', title: 'Ignored' })
    dispatch(FRAME_ORIGIN, frameSource, { type: 'pando:title', title: 'Ignored' })
    expect(onTitle).not.toHaveBeenCalled()
    bridge.dispose()
  })

  it('posts parent messages to the frame origin only', () => {
    const framePostMessage = vi.fn()
    const frameSource = { postMessage: framePostMessage } as unknown as MessageEventSource
    const unknownOriginPost = vi.fn()

    const parentBridge = createProjectFrameParentBridge({
      getTargetBySource: () => null,
      getTargetByProjectId: (projectId) => {
        if (projectId === 'proj-1') {
          return { projectId, origin: FRAME_ORIGIN, source: frameSource, postMessage: framePostMessage }
        }
        if (projectId === 'proj-2') {
          return { projectId, origin: '', source: frameSource, postMessage: unknownOriginPost }
        }
        return null
      },
      onTitle: vi.fn(),
      onBusy: vi.fn(),
      onNotification: vi.fn(),
      onShortcut: vi.fn(),
    })

    parentBridge.focus('proj-1')
    parentBridge.sendTheme('proj-1', 'pando-dark', 'blue', 'large')
    parentBridge.sendLanguage('proj-1', 'ja')
    parentBridge.focus('proj-2')

    expect(framePostMessage).toHaveBeenNthCalledWith(1, { type: 'pando:focus' }, FRAME_ORIGIN)
    expect(framePostMessage).toHaveBeenNthCalledWith(2, {
      type: 'pando:theme',
      themeId: 'pando-dark',
      accent: 'blue',
      uiSize: 'large',
    }, FRAME_ORIGIN)
    expect(framePostMessage).toHaveBeenNthCalledWith(3, { type: 'pando:language', lang: 'ja' }, FRAME_ORIGIN)
    expect(unknownOriginPost).not.toHaveBeenCalled()

    parentBridge.dispose()
  })

  it('child bridge talks to the injected parent origin only', () => {
    const onFocus = vi.fn()
    const onTheme = vi.fn()
    const onLanguage = vi.fn()
    const parentPostMessage = vi.fn()
    const parentWindow = { postMessage: parentPostMessage } as unknown as Window
    const hostWindow = Object.assign(window, { __PANDO_PARENT_ORIGIN__: PARENT_ORIGIN })

    const childBridge = createProjectChildBridge({
      hostWindow,
      parentWindow,
      onFocus,
      onTheme,
      onLanguage,
    })

    childBridge.postTitle('Nested terminal')
    childBridge.postBusy(true)
    childBridge.postNotification('info', 'Linked')
    childBridge.postShortcut({ key: '1', ctrl: true, alt: true, shift: false, meta: false })

    expect(parentPostMessage).toHaveBeenNthCalledWith(1, { type: 'pando:title', title: 'Nested terminal' }, PARENT_ORIGIN)
    expect(parentPostMessage).toHaveBeenNthCalledWith(2, { type: 'pando:busy', busy: true }, PARENT_ORIGIN)
    expect(parentPostMessage).toHaveBeenNthCalledWith(3, {
      type: 'pando:notification',
      level: 'info',
      message: 'Linked',
    }, PARENT_ORIGIN)
    expect(parentPostMessage).toHaveBeenNthCalledWith(4, {
      type: 'pando:shortcut',
      key: '1',
      ctrl: true,
      alt: true,
      shift: false,
      meta: false,
    }, PARENT_ORIGIN)

    // The child's own origin (the frame origin, shared with sibling children),
    // another site and a window that is not the parent are all ignored.
    dispatch(window.location.origin, parentWindow, { type: 'pando:focus' })
    dispatch('https://example.invalid', parentWindow, { type: 'pando:focus' })
    dispatch(PARENT_ORIGIN, window, { type: 'pando:focus' })
    expect(onFocus).not.toHaveBeenCalled()

    dispatch(PARENT_ORIGIN, parentWindow, { type: 'pando:focus' })
    dispatch(PARENT_ORIGIN, parentWindow, { type: 'pando:theme', themeId: 'paper-light', accent: null, uiSize: 'small' })
    dispatch(PARENT_ORIGIN, parentWindow, { type: 'pando:language', lang: 'de' })
    dispatch(PARENT_ORIGIN, parentWindow, { type: 'pando:theme', themeId: 'paper-light', accent: null, uiSize: 'huge' })

    expect(onFocus).toHaveBeenCalledTimes(1)
    expect(onTheme).toHaveBeenCalledTimes(1)
    expect(onTheme).toHaveBeenCalledWith({
      type: 'pando:theme',
      themeId: 'paper-light',
      accent: null,
      uiSize: 'small',
    })
    expect(onLanguage).toHaveBeenCalledWith({ type: 'pando:language', lang: 'de' })

    childBridge.dispose()
    delete (window as { __PANDO_PARENT_ORIGIN__?: string }).__PANDO_PARENT_ORIGIN__
  })

  it('child bridge stays silent without a parent origin', () => {
    const parentPostMessage = vi.fn()
    const parentWindow = { postMessage: parentPostMessage } as unknown as Window
    const onFocus = vi.fn()

    const childBridge = createProjectChildBridge({
      parentWindow,
      parentOrigin: null,
      onFocus,
      onTheme: vi.fn(),
      onLanguage: vi.fn(),
    })
    childBridge.postTitle('nobody listens')
    dispatch(PARENT_ORIGIN, parentWindow, { type: 'pando:focus' })
    dispatch(window.location.origin, parentWindow, { type: 'pando:focus' })

    expect(parentPostMessage).not.toHaveBeenCalled()
    expect(onFocus).not.toHaveBeenCalled()
    childBridge.dispose()
  })

  it('derives frame origins and refuses same-origin or non-http frames', () => {
    expect(projectFrameOrigin(`${FRAME_ORIGIN}/p/proj-1/?ticket=abc`, PARENT_ORIGIN)).toBe(FRAME_ORIGIN)
    expect(projectFrameOrigin(`${PARENT_ORIGIN}/p/proj-1/`, PARENT_ORIGIN)).toBeNull()
    expect(projectFrameOrigin('/api/v1/projects/proj-1/web/', PARENT_ORIGIN)).toBeNull()
    expect(projectFrameOrigin('javascript:alert(1)', PARENT_ORIGIN)).toBeNull()
  })

  it('reads only a well-formed injected parent origin', () => {
    expect(readInjectedParentOrigin({ __PANDO_PARENT_ORIGIN__: PARENT_ORIGIN } as Window & { __PANDO_PARENT_ORIGIN__?: string })).toBe(PARENT_ORIGIN)
    expect(readInjectedParentOrigin({ __PANDO_PARENT_ORIGIN__: `${PARENT_ORIGIN}/path` } as Window & { __PANDO_PARENT_ORIGIN__?: string })).toBeNull()
    expect(readInjectedParentOrigin({ __PANDO_PARENT_ORIGIN__: 'not a url' } as Window & { __PANDO_PARENT_ORIGIN__?: string })).toBeNull()
    expect(readInjectedParentOrigin({} as Window)).toBeNull()
  })
})
