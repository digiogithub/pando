import { useContext, type ImgHTMLAttributes } from 'react'
import MarkdownLink, { InsideLink } from './MarkdownLink'

/**
 * An image in text that the model wrote. The browser would fetch it as soon as
 * it is shown, and the address can carry what the conversation says, so a file
 * or a page that gives the model instructions could send it away. Nothing is
 * loaded: the text and the address are shown, and the user decides.
 */
export default function MarkdownImage({ src, alt }: ImgHTMLAttributes<HTMLImageElement>) {
  const insideLink = useContext(InsideLink)
  const address = typeof src === 'string' ? src : ''
  const text = [alt, address && `(${address})`].filter(Boolean).join(' ')
  // A link inside a link is not valid, and the outer one may lead elsewhere.
  if (!address || insideLink) return <span>{text}</span>
  return <MarkdownLink href={address}>{text}</MarkdownLink>
}
