import {
  createBrowserRouter,
  createRoutesFromElements,
  Navigate,
  Outlet,
  Route,
  RouterProvider,
  useNavigate,
} from 'react-router-dom'
import { Suspense, useState, useEffect, useCallback } from 'react'
import MainLayout from '@/components/layout/MainLayout'
import LoadingSpinner from '@/components/shared/LoadingSpinner'
import ErrorBoundary from '@/components/shared/ErrorBoundary'
import NotFound from '@/components/shared/NotFound'
import { ToastContainer } from '@/components/shared/Toast'
import SplashScreen, { type SplashStatus } from '@/components/splash/SplashScreen'
import ChatView from '@/components/chat/ChatView'
import SimpleChatView from '@/components/chat/SimpleChatView'
import SettingsView from '@/components/settings/SettingsView'
import LogsView from '@/components/logs/LogsView'
import OrchestratorView from '@/components/orchestrator/OrchestratorView'
import TerminalView from '@/components/terminal/TerminalView'
import AgentVcsView from '@/components/agentvcs/AgentVcsView'
import SelfImprovementView from '@/components/evaluator/SelfImprovementView'
import CodeEditorView from '@/components/editor/CodeEditorView'
import ProjectsView from '@/components/projects/ProjectsView'
import ProjectWorkspace from '@/components/projects/ProjectWorkspace'
import DesignView from '@/components/design/DesignView'
import DesignRouteEffects from '@/components/design/DesignRouteEffects'
import InstancesPanel from '@/components/instances/InstancesPanel'
import LoginDialog from '@/components/auth/LoginDialog'
import GateScreen from '@/components/gate/GateScreen'
import { useGateStore } from '@pando/client/stores/gateStore'
import { authenticate, checkHealth } from '@pando/client/services/auth'
import { BasicAuthRequiredError } from '@pando/client/services/api'
import { useLanguageSync } from '@/hooks/useLanguageSync'
import PWAInstallPrompt from '@/components/shared/PWAInstallPrompt'
import { useNotificationsStore } from '@pando/client/stores/notificationsStore'
import { useSessionEventsStore } from '@pando/client/stores/sessionEventsStore'
import { useLayoutStore } from '@pando/client/stores/layoutStore'
import { useExtensionPanelsStore } from '@pando/client/stores/extensionPanelsStore'
import ExtensionPanelPage from '@/components/extensions/ExtensionPanelPage'
import { installPandoUI } from '@/lib/pandoUI'
import { getRouterBasename, isRootRouterBasename } from '@/lib/runtimeConfig'
import { useThemeStore } from '@/hooks/useTheme'
import { useProjectChildBridge } from '@/hooks/useProjectChildBridge'

/**
 * Global Ctrl/Cmd+Shift+L flips light/dark from any route (including the
 * standalone ones outside MainLayout). From 'system' it switches explicitly
 * to the opposite of the resolved mode.
 */
function useThemeToggleShortcut() {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.shiftKey && !e.altKey && e.code === 'KeyL') {
        e.preventDefault()
        useThemeStore.getState().toggleMode()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])
}

function InitialModeRedirect() {
  const navigate = useNavigate()
  const chatMode = useLayoutStore((s) => s.chatMode)
  // `/?mode=advanced` (desktop menu "Simple Mode" off) leaves the simple mode
  // instead of bouncing straight back into it.
  useEffect(() => {
    if (new URLSearchParams(window.location.search).get('mode') === 'advanced') {
      useLayoutStore.getState().setChatMode('advanced')
      navigate('/', { replace: true })
      return
    }
    if (chatMode === 'simple') {
      navigate('/chat/simple', { replace: true })
    }
  }, [chatMode, navigate])
  return <ChatView />
}

/**
 * Root route element: everything that used to wrap <Routes> inside the
 * <BrowserRouter>. It renders inside the router, so hooks such as useNavigate
 * and useLocation keep working for every descendant.
 */
function RootLayout() {
  useProjectChildBridge()
  return (
    <Suspense
      fallback={
        <div className="flex h-screen items-center justify-center bg-bg">
          <LoadingSpinner size={32} />
        </div>
      }
    >
      <ErrorBoundary>
        <DesignRouteEffects />
        <Outlet />
      </ErrorBoundary>
    </Suspense>
  )
}

/**
 * A data router (instead of <BrowserRouter>) so views can use `useBlocker`,
 * e.g. Settings guarding unsaved changes on in-app navigation. It is created
 * once at module load; it is only rendered once the splash/login gate passes.
 */
const routerBasename = getRouterBasename()

const router = createBrowserRouter(
  createRoutesFromElements(
    <Route element={<RootLayout />}>
      {/* Standalone — no layout */}
      <Route path="/editor" element={<CodeEditorView />} />

      {/* Main layout */}
      <Route path="/" element={<MainLayout />}>
        <Route index element={<InitialModeRedirect />} />
        <Route path="chat" element={<ChatView />} />
        <Route path="chat/simple" element={<SimpleChatView />} />
        <Route path="orchestrator" element={<OrchestratorView />} />
        <Route path="logs" element={<LogsView />} />
        <Route path="snapshots" element={<AgentVcsView />} />
        <Route path="evaluator" element={<SelfImprovementView />} />
        <Route path="editor" element={<Navigate to="/editor" replace />} />
        <Route path="terminal" element={<TerminalView />} />
        <Route path="settings" element={<SettingsView />} />
        <Route path="projects" element={<ProjectsView />} />
        <Route path="projects/:id/workspace" element={<ProjectWorkspace />} />
        {/* Both routes render the same view: the gallery without an id,
            the Studio with one, so a Studio URL survives a reload. */}
        <Route path="design" element={<DesignView />} />
        <Route path="design/:id" element={<DesignView />} />
        <Route path="instances" element={<InstancesPanel />} />
        <Route path="ext/:panelId" element={<ExtensionPanelPage />} />
        <Route path="*" element={<NotFound />} />
      </Route>

      {/* Top-level 404 */}
      <Route path="*" element={<NotFound />} />
    </Route>,
  ),
  { basename: routerBasename },
)

function App() {
  useLanguageSync()
  useThemeToggleShortcut()
  const [splashStatus, setSplashStatus] = useState<SplashStatus>('connecting')
  const [showSplash, setShowSplash] = useState(true)
  const [needsLogin, setNeedsLogin] = useState(false)
  const gateClosed = useGateStore((s) => !s.gate.ready)
  const connectNotifications = useNotificationsStore((s) => s.connect)
  const disconnectNotifications = useNotificationsStore((s) => s.disconnect)
  const connectSessionEvents = useSessionEventsStore((s) => s.connect)
  const disconnectSessionEvents = useSessionEventsStore((s) => s.disconnect)

  const initApp = useCallback(async () => {
    setSplashStatus('connecting')
    try {
      const healthy = await checkHealth()
      if (!healthy) {
        setSplashStatus('error')
        setTimeout(() => setShowSplash(false), 3000)
        return
      }
      setSplashStatus('authenticating')
      await authenticate()
      setNeedsLogin(false)
      // An extension may keep the host closed (CORE-27); read it before the
      // shell mounts, so a closed host shows the gate and not a wall of errors.
      await useGateStore.getState().refresh()
      setSplashStatus('ready')
    } catch (err) {
      if (err instanceof BasicAuthRequiredError) {
        // The server is exposed off-localhost and requires credentials: hand over
        // to the login dialog instead of falling through to the error splash.
        setNeedsLogin(true)
        setShowSplash(false)
        return
      }
      setSplashStatus('error')
      // After 3 seconds on error, let the app through anyway (backend may be optional)
      setTimeout(() => setShowSplash(false), 3000)
    }
  }, [])

  useEffect(() => {
    void initApp()
  }, [initApp])

  // The extension UI manifest is fixed for the life of the binary, so it is
  // fetched once. installPandoUI must run before any panel module is imported,
  // because a panel reaches the shell through window.__PANDO_UI__.
  const loadExtensionPanels = useExtensionPanelsStore((s) => s.load)
  useEffect(() => {
    installPandoUI()
    // Asked again when the host is ready and when its gate opens: an earlier
    // attempt may have been refused.
    void loadExtensionPanels()
  }, [loadExtensionPanels, splashStatus, gateClosed])

  // Connect to the notifications SSE stream once the app is ready.
  useEffect(() => {
    if (!showSplash && splashStatus === 'ready' && !gateClosed) {
      connectNotifications()
      return () => disconnectNotifications()
    }
  }, [showSplash, splashStatus, gateClosed, connectNotifications, disconnectNotifications])

  // Push session list changes (new/updated/deleted sessions, subagent runs)
  // into the sidebar instead of polling for them.
  useEffect(() => {
    if (!showSplash && splashStatus === 'ready' && !gateClosed) {
      connectSessionEvents()
      return () => disconnectSessionEvents()
    }
  }, [showSplash, splashStatus, gateClosed, connectSessionEvents, disconnectSessionEvents])

  return (
    <>
      {showSplash && (
        <SplashScreen status={splashStatus} onDone={() => setShowSplash(false)} />
      )}

      {needsLogin && (
        <LoginDialog
          onSuccess={() => {
            setShowSplash(true)
            void initApp()
          }}
        />
      )}

      {!showSplash && !needsLogin && gateClosed && <GateScreen />}
      {!showSplash && !needsLogin && !gateClosed && <RouterProvider router={router} />}

      <ToastContainer />
      {isRootRouterBasename() && <PWAInstallPrompt />}
    </>
  )
}

export default App
