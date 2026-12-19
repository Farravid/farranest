// The setup wizard keeps the step it is on, so reloading the page resumes it
// there instead of going back to the Docker step.
export type SetupStep = 'admin' | 'docker' | 'ntfy' | 'ai' | 'done'

export const setupStepKey = 'farranest.setupStep'

const resumable: SetupStep[] = ['docker', 'ntfy', 'ai', 'done']

export function resumeStep(startAt: SetupStep, saved: string | null): SetupStep {
  // No admin yet means a new install: a saved step belongs to an older one.
  if (startAt === 'admin') return 'admin'
  return resumable.find((s) => s === saved) ?? startAt
}
