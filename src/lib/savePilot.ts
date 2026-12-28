import { useState } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, setQueryData } from '../api/store'
import type { PilotSettingsInput, PilotStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { useI18n } from '../i18n'

export function useSavePilot() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const save = async (patch: PilotSettingsInput, ok?: string) => {
    setBusy(true)
    try {
      setQueryData('/pilot', await api.put<PilotStatus>('/pilot', patch))
      invalidate('/pilot/')
      toast({ text: ok ?? t('pilot.saved') })
      return true
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
      return false
    } finally {
      setBusy(false)
    }
  }
  return { save, busy }
}
