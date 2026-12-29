import type { Container, Status } from '../api/types'

const STATE_STATUS: Record<Container['state'], Status> = {
  running: 'up',
  exited: 'down',
  dead: 'down',
  restarting: 'degraded',
  paused: 'paused',
  created: 'unknown',
}

export function containerStatus(c: Pick<Container, 'state' | 'health'>): Status {
  if (c.state === 'running' && c.health === 'unhealthy') return 'down'
  if (c.state === 'running' && c.health === 'starting') return 'degraded'
  return STATE_STATUS[c.state]
}
