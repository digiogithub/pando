import { useEffect, useMemo, useRef, useState } from 'react'
import { useLocation } from 'react-router-dom'
import api from '@pando/client/services/api'
import { useSettingsStore } from '@pando/client/stores/settingsStore'
import { useProjectTabsStore } from '@pando/client/stores/projectTabsStore'
import { useToastStore } from '@pando/client/stores/toastStore'
import { useTheme } from '@/hooks/useTheme'
import { readWorkspaceProjectId } from '@/hooks/useProjectTabRouteSync'
import { createProjectFrameParentBridge, projectFrameOrigin } from '@/lib/projectFrameBridge'
import { useUIScale } from '@/components/settings/uiScale'
import {
  handleShellKeyboardShortcut,
  type ProjectTabBarController,
  type ShellShortcutActions,
} from './ProjectTabBarControls'

interface CachedFrame {
  projectId: string
  name: string
  /** Ticket URL on the frame origin; null while it is being fetched. */
  src: string | null
  origin: string | null
  /** Bumped to remount the iframe with a fresh ticket (retry). */
  generation: number
  /** No usable frame URL could be obtained; waits for a retry. */
  failed: boolean
}

interface ProjectWebTicketResponse {
  web_url?: string
  frame_origin?: string
}

// Ticket URLs are single use: one handed out by open/list is used for the first
// mount only, every later mount asks for a fresh ticket.
const consumedFrameURLs = new Set<string>()

async function resolveFrameSource(
  projectId: string,
  webUrl: string | undefined,
): Promise<{ src: string; origin: string } | null> {
  const parentOrigin = window.location.origin
  if (webUrl && webUrl.includes('ticket=') && !consumedFrameURLs.has(webUrl)) {
    consumedFrameURLs.add(webUrl)
    const origin = projectFrameOrigin(webUrl, parentOrigin)
    if (origin) return { src: webUrl, origin }
  }
  const response = await api.post<ProjectWebTicketResponse>(
    `/api/v1/projects/${encodeURIComponent(projectId)}/web/ticket`,
    {},
  )
  const src = response.web_url
  const origin = src ? projectFrameOrigin(src, parentOrigin) : null
  if (!src || !origin) return null
  consumedFrameURLs.add(src)
  return { src, origin }
}

/**
 * Probes the frame listener without reading anything: a no-cors request still
 * fails when the port is closed or the browser refuses its certificate (a
 * self-signed certificate is accepted per origin, so a plain browser may need
 * to accept the frame port separately).
 */
async function frameOriginReachable(origin: string): Promise<boolean> {
  if (typeof fetch !== 'function') return true
  try {
    await fetch(`${origin}/health`, { mode: 'no-cors', cache: 'no-store', credentials: 'omit' })
    return true
  } catch {
    return false
  }
}

function focusFrame(frame: HTMLIFrameElement) {
  if (typeof navigator !== 'undefined' && /jsdom/i.test(navigator.userAgent)) {
    return
  }
  frame.focus()
  try {
    frame.contentWindow?.focus()
  } catch {
    // Browsers may reject this if the frame is not ready yet.
  }
}

export default function ProjectFrameHost({
  controller,
  shortcutActions,
}: {
  controller: ProjectTabBarController
  shortcutActions: ShellShortcutActions
}) {
  const location = useLocation()
  const tabs = useProjectTabsStore((state) => state.tabs)
  const focusRequestId = useProjectTabsStore((state) => state.focusRequestId)
  const language = useSettingsStore((state) => state.config.language)
  const uiSize = useUIScale()
  const { themeId, accent } = useTheme()

  const frameRefs = useRef(new Map<string, HTMLIFrameElement>())
  const frameOrigins = useRef(new Map<string, string>())
  const resolving = useRef(new Set<string>())
  const [frames, setFrames] = useState<CachedFrame[]>([])

  useEffect(() => {
    setFrames((current) => {
      const next = new Map(current.map((frame) => [frame.projectId, frame]))
      const openIds = new Set(tabs.map((tab) => tab.projectId))

      for (const projectId of next.keys()) {
        if (!openIds.has(projectId)) {
          next.delete(projectId)
          frameRefs.current.delete(projectId)
          frameOrigins.current.delete(projectId)
        }
      }

      for (const tab of tabs) {
        if (tab.state !== 'running') continue
        const existing = next.get(tab.projectId)
        if (!existing) {
          next.set(tab.projectId, {
            projectId: tab.projectId,
            name: tab.name,
            src: null,
            origin: null,
            generation: 0,
            failed: false,
          })
        } else if (tab.frameStatus === 'pending' && (existing.src || existing.failed)) {
          // Retry requested from the workspace: remount with a fresh ticket.
          next.set(tab.projectId, {
            ...existing,
            name: tab.name,
            src: null,
            origin: null,
            generation: existing.generation + 1,
            failed: false,
          })
        } else if (existing.name !== tab.name) {
          next.set(tab.projectId, { ...existing, name: tab.name })
        }
      }

      const ordered = tabs
        .map((tab) => next.get(tab.projectId))
        .filter((frame): frame is CachedFrame => Boolean(frame))
      const unchanged = ordered.length === current.length && ordered.every((frame, index) => frame === current[index])
      return unchanged ? current : ordered
    })
  }, [tabs])

  // Fetch a ticket for every frame that has none yet, then check the browser
  // can reach the frame origin at all.
  useEffect(() => {
    for (const frame of frames) {
      if (frame.src || frame.failed || resolving.current.has(frame.projectId)) continue
      const tab = tabs.find((entry) => entry.projectId === frame.projectId)
      if (!tab) continue
      resolving.current.add(frame.projectId)
      const { projectId, generation } = frame
      const setRuntime = useProjectTabsStore.getState().setRuntimeState
      setRuntime(projectId, { frameStatus: 'checking' })
      void (async () => {
        let resolved: { src: string; origin: string } | null
        try {
          resolved = await resolveFrameSource(projectId, generation === 0 ? tab.webUrl : undefined)
        } catch {
          resolved = null
        } finally {
          resolving.current.delete(projectId)
        }
        if (!resolved) {
          setFrames((current) =>
            current.map((entry) =>
              entry.projectId === projectId && entry.generation === generation ? { ...entry, failed: true } : entry,
            ),
          )
          setRuntime(projectId, { frameStatus: 'unavailable' })
          return
        }
        const { src, origin } = resolved
        frameOrigins.current.set(projectId, origin)
        setFrames((current) =>
          current.map((entry) =>
            entry.projectId === projectId && entry.generation === generation && !entry.src
              ? { ...entry, src, origin }
              : entry,
          ),
        )
        const reachable = await frameOriginReachable(origin)
        setRuntime(projectId, { frameStatus: reachable ? 'ready' : 'unreachable', frameOrigin: origin })
      })()
    }
  }, [frames, tabs])

  useEffect(() => {
    const bridge = createProjectFrameParentBridge({
      getTargetBySource: (source) => {
        for (const [projectId, frame] of frameRefs.current.entries()) {
          if (frame.contentWindow === source) {
            return {
              projectId,
              origin: frameOrigins.current.get(projectId) ?? '',
              source,
              postMessage: (message, targetOrigin) => frame.contentWindow?.postMessage(message, targetOrigin),
            }
          }
        }
        return null
      },
      getTargetByProjectId: (projectId) => {
        const frame = frameRefs.current.get(projectId)
        if (!frame || !frame.contentWindow) return null
        return {
          projectId,
          origin: frameOrigins.current.get(projectId) ?? '',
          source: frame.contentWindow,
          postMessage: (message, targetOrigin) => frame.contentWindow?.postMessage(message, targetOrigin),
        }
      },
      onTitle: (projectId, title) =>
        useProjectTabsStore.getState().setRuntimeState(projectId, { childTitle: title }),
      onBusy: (projectId, busy) =>
        useProjectTabsStore.getState().setRuntimeState(projectId, { busy }),
      onNotification: (_projectId, level, message) =>
        useToastStore.getState().addToast(message, level),
      onShortcut: (_projectId, shortcut) => {
        handleShellKeyboardShortcut(
          {
            ctrlKey: shortcut.ctrl,
            altKey: shortcut.alt,
            metaKey: shortcut.meta,
            shiftKey: shortcut.shift,
            key: shortcut.key,
          },
          controller,
          shortcutActions,
        )
      },
    })

    return () => bridge.dispose()
  }, [controller, shortcutActions])

  const workspaceProjectId = readWorkspaceProjectId(location.pathname)
  const activeRunningTab = useMemo(
    () =>
      workspaceProjectId
        ? tabs.find((tab) => tab.projectId === workspaceProjectId && tab.state === 'running')
        : null,
    [tabs, workspaceProjectId],
  )

  useEffect(() => {
    if (!workspaceProjectId || !activeRunningTab) return

    const frame = frameRefs.current.get(workspaceProjectId)
    const origin = frameOrigins.current.get(workspaceProjectId)
    if (!frame?.contentWindow || !origin) return

    focusFrame(frame)
    frame.contentWindow.postMessage({ type: 'pando:focus' }, origin)
  }, [activeRunningTab, focusRequestId, workspaceProjectId])

  useEffect(() => {
    for (const [projectId, frame] of frameRefs.current.entries()) {
      const origin = frameOrigins.current.get(projectId)
      if (!frame.contentWindow || !origin) continue
      frame.contentWindow.postMessage({ type: 'pando:theme', themeId, accent, uiSize }, origin)
      frame.contentWindow.postMessage({ type: 'pando:language', lang: language }, origin)
      if (projectId === workspaceProjectId && activeRunningTab) {
        frame.contentWindow.postMessage({ type: 'pando:focus' }, origin)
      }
    }
  }, [accent, activeRunningTab, language, themeId, uiSize, workspaceProjectId])

  if (frames.length === 0) return null

  return (
    <div className="shell-projectframes" aria-hidden={workspaceProjectId ? undefined : true}>
      {frames.map((frame) => {
        const visible = frame.projectId === workspaceProjectId && activeRunningTab?.projectId === frame.projectId
        if (!frame.src || !frame.origin) return null
        const origin = frame.origin
        return (
          <iframe
            key={`${frame.projectId}#${frame.generation}`}
            ref={(element) => {
              if (element) {
                frameRefs.current.set(frame.projectId, element)
              } else {
                frameRefs.current.delete(frame.projectId)
              }
            }}
            src={frame.src}
            title={frame.name}
            className="shell-projectframe"
            data-visible={visible || undefined}
            allow="clipboard-read; clipboard-write"
            hidden={!visible}
            inert={!visible}
            onLoad={() => {
              const current = frameRefs.current.get(frame.projectId)
              if (!current?.contentWindow) return
              current.contentWindow.postMessage({ type: 'pando:theme', themeId, accent, uiSize }, origin)
              current.contentWindow.postMessage({ type: 'pando:language', lang: language }, origin)
              if (frame.projectId === workspaceProjectId && activeRunningTab?.projectId === frame.projectId) {
                current.contentWindow.postMessage({ type: 'pando:focus' }, origin)
              }
            }}
          />
        )
      })}
    </div>
  )
}
