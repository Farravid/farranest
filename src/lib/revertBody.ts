import type { UpdateRun } from '../api/types'

export const revertBody = (mode: UpdateRun['mode']) =>
  mode === 'inplace' ? 'upd.revertBodyInplace' : mode === 'compose' ? 'upd.revertBodyCompose' : 'upd.revertBodyGit'
