import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { SessionFeedbackRating } from '@pando/client/types'
import { useEvaluatorStore } from '@pando/client/stores/evaluatorStore'
import { proposalErrorMessage } from '@pando/client/stores/skillProposalsStore'
import { useToastStore } from '@pando/client/stores/toastStore'
import { IconButton } from '@/components/ui'
import { MessageSquarePlus, ThumbsDown, ThumbsUp } from '@/components/ui/icons'
import { useDialogs } from '@/components/shared/useDialogs'
import { interpolate } from '@/utils/interpolate'

/**
 * Thumbs up / down for the current session. A click records the rating right
 * away (POST /api/v1/evaluator/sessions/{id}/feedback); once rated, a third
 * button lets the user attach a note, which re-sends the rating with it.
 * Renders nothing without a session.
 */
export default function SessionFeedbackButtons({ sessionId }: { sessionId: string | null }) {
  const { t } = useTranslation()
  const sendSessionFeedback = useEvaluatorStore((s) => s.sendSessionFeedback)
  const addToast = useToastStore((s) => s.addToast)
  const { prompt, dialogs } = useDialogs()
  const [rating, setRating] = useState<SessionFeedbackRating | null>(null)
  const [busy, setBusy] = useState<SessionFeedbackRating | null>(null)

  // A rating belongs to one session.
  useEffect(() => {
    setRating(null)
    setBusy(null)
  }, [sessionId])

  if (!sessionId) return null

  const send = async (value: SessionFeedbackRating, note?: string) => {
    setBusy(value)
    try {
      const res = await sendSessionFeedback(sessionId, value, note)
      setRating(value)
      if (res?.skipped) {
        addToast(
          interpolate(t('chat.feedback.skipped', { defaultValue: 'Feedback saved: {{reason}}', reason: res.skipped }), {
            reason: res.skipped,
          }),
          'info',
        )
      } else {
        const reward = typeof res?.reward === 'number' ? res.reward.toFixed(2) : '?'
        addToast(
          interpolate(t('chat.feedback.recorded', { defaultValue: 'Feedback recorded (reward {{reward}})', reward }), {
            reward,
          }),
          'success',
        )
      }
    } catch (err) {
      addToast(
        `${t('chat.feedback.failed', 'Feedback failed')}: ${proposalErrorMessage(err)}`,
        'error',
      )
    } finally {
      setBusy(null)
    }
  }

  const addNote = async () => {
    if (!rating) return
    const note = await prompt({
      title: t('chat.feedback.noteTitle', 'Add a note to your rating'),
      label: t('chat.feedback.noteLabel', 'What went well or wrong?'),
      confirmLabel: t('chat.feedback.noteSend', 'Send'),
      cancelLabel: t('chat.feedback.noteCancel', 'Cancel'),
    })
    if (note) await send(rating, note)
  }

  return (
    <div className="chat-feedback" data-testid="session-feedback">
      <span className="chat-feedback-label">{t('chat.feedback.label', 'Rate this session')}</span>
      <IconButton
        size="sm"
        aria-label={t('chat.feedback.good', 'Good session')}
        tooltip
        icon={<ThumbsUp size={14} />}
        active={rating === 'good'}
        loading={busy === 'good'}
        disabled={busy !== null}
        onClick={() => void send('good')}
      />
      <IconButton
        size="sm"
        aria-label={t('chat.feedback.bad', 'Bad session')}
        tooltip
        icon={<ThumbsDown size={14} />}
        active={rating === 'bad'}
        loading={busy === 'bad'}
        disabled={busy !== null}
        onClick={() => void send('bad')}
      />
      {rating && (
        <IconButton
          size="sm"
          aria-label={t('chat.feedback.addNote', 'Add a note')}
          tooltip
          icon={<MessageSquarePlus size={14} />}
          disabled={busy !== null}
          onClick={() => void addNote()}
        />
      )}
      {dialogs}
    </div>
  )
}
