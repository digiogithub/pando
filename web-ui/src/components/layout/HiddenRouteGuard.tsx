import { useEffect, type ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router-dom'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'

/**
 * Keeps a page the UI policy hides (CORE-14, `hiddenRoutes`) from being shown
 * when it is reached directly, by a bookmark or a stale link: the sidebar and
 * the quick menu already leave it out. The chat is never hidden, so it is
 * where a hidden route lands.
 *
 * Hiding a page is presentation only; the data behind it is protected, where
 * it needs to be, by the configuration it comes from.
 */
export default function HiddenRouteGuard({ children }: { children: ReactNode }) {
  const location = useLocation()
  const load = useUIPolicyStore((s) => s.load)
  const hidden = useUIPolicyStore((s) => s.isRouteHidden)
  // Subscribing to the list re-renders the guard when the policy changes.
  useUIPolicyStore((s) => s.policy.hiddenRoutes)
  useEffect(() => { void load() }, [load])

  const path = location.pathname
  const onChat = path === '/' || path === '/chat' || path.startsWith('/chat/')
  if (!onChat && hidden(path)) {
    return <Navigate to="/" replace />
  }
  return <>{children}</>
}
