import { ApiError } from '../api/client.ts'
import type { T } from '../i18n'

/** What the hub says about a failure, or a generic text when it only sends a code. */
export const errText = (err: unknown, t: T) => (err instanceof ApiError && err.message && err.message !== err.code ? err.message : t('error.generic.title'))
