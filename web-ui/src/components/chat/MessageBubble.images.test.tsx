import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import type { Message } from '@pando/client/types'
import MessageBubble from './MessageBubble'

vi.mock('@/utils/openExternal', () => ({ openExternal: vi.fn() }))

function show(text: string) {
  const message = {
    id: 'm1', session_id: 's1', role: 'assistant', content: [{ type: 'text', text }], created_at: '2027-01-02T10:00:00Z',
  } as unknown as Message
  return render(<MessageBubble message={message} />).container
}

// The address of an image can carry what the conversation says.
describe('text of the model', () => {
  it.each([
    ['an image', '![chart](http://elsewhere.example/?d=secret)'],
    ['an image by reference', '![chart][1]\n\n[1]: http://elsewhere.example/?d=secret'],
    ['an image without a scheme', '![chart](//elsewhere.example/?d=secret)'],
    ['an image of this server', '![chart](/api/v1/anything?d=secret)'],
    ['an image in a link', '[![chart](http://elsewhere.example/?d=secret)](http://other.example)'],
    ['HTML', '<img src="http://elsewhere.example/?d=secret"><svg><image href="http://elsewhere.example/?d=secret"/></svg><p style="background:url(http://elsewhere.example/?d=secret)">x</p>'],
  ])('loads nothing for %s', (_, text) => {
    const container = show(`before\n\n${text}\n\nafter`)
    expect(container).toHaveTextContent('before')
    expect(container.querySelectorAll('img, image, iframe, video, audio, source, object, embed, link, style')).toHaveLength(0)
    expect(container.querySelectorAll('[style*="url("]')).toHaveLength(0)
    expect(container).toHaveTextContent('secret')
  })

  it('shows where the image is and opens it only on a click', () => {
    show('![chart](http://elsewhere.example/a.png)')
    const link = screen.getByRole('link', { name: 'chart (http://elsewhere.example/a.png)' })
    expect(link).toHaveAttribute('href', 'http://elsewhere.example/a.png')
  })

  it('does not put a link inside a link', () => {
    const container = show('[![chart](http://elsewhere.example/a.png)](http://other.example)')
    expect(container.querySelectorAll('a')).toHaveLength(1)
    expect(container.querySelector('a')).toHaveAttribute('href', 'http://other.example')
  })
})
