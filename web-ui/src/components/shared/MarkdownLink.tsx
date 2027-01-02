import { createContext, type AnchorHTMLAttributes, type MouseEvent } from 'react'
import { openExternal } from '@/utils/openExternal'

/** True for what is rendered inside a Markdown link. */
export const InsideLink = createContext(false)

function isAbsoluteHttpUrl(href: string): boolean {
  return /^https?:\/\//i.test(href)
}

export default function MarkdownLink({ href, onClick, ...props }: AnchorHTMLAttributes<HTMLAnchorElement>) {
  const handleClick = (event: MouseEvent<HTMLAnchorElement>) => {
    onClick?.(event)
    if (event.defaultPrevented || !href) return
    if (href.startsWith('design://')) {
      event.preventDefault()
      return
    }
    if (!isAbsoluteHttpUrl(href)) return
    event.preventDefault()
    void openExternal(href)
  }

  return (
    <InsideLink.Provider value>
      <a {...props} href={href} onClick={handleClick} />
    </InsideLink.Provider>
  )
}
