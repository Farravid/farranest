// Exact keys: a heartbeat for one monitor must not refetch every other monitor's history.
export const EVENT_KEYS: Record<string, string[]> = {
  monitor: ['/monitors', '/monitors?*', '/services', '/services?*', '/uptime/summary', '/backups', '/jobs*', '/packages'],
  incident: ['/incidents*', '/uptime/summary'],
  discovered: ['/discovered', '/ignored', '/discovery/providers'],
  services: ['/services', '/services?*', '/ignored'],
  audit: ['/audit'],
  settings: ['/settings', '/skills', '/notes', '/learned-skills', '/outbound', '/widgets', '/chat/status', '/proxmox', '/status-page', '/settings/updates', '/settings/network', '/settings/notifications'],
  machine: ['/machines', '/ignored'],
  container: ['/containers*'],
  unit: [],
  review: ['/review', '/services', '/services?*', '/monitors', '/ignored'],
  runbook: ['/runbooks*'],
  approval: ['/approvals*', '/review', '/tasks*'],
  handsoff: ['/hands-off'],
  device: ['/devices*', '/widgets/devices'],
  scanner: ['/network/scanner'],
  update: ['/updates*', '/widgets/updates', '/services', '/services?*'],
  chat: ['/chat/conversations'],
  homelab: ['/homelab*'],
  agent: ['/agents*'],
  pilot: ['/pilot*', '/review', '/monitors*', '/services*', '/devices*'],
  jobs: ['/backups', '/jobs*', '/packages'],
  packages: ['/packages'],
  tasks: ['/tasks*', '/jobs*', '/backups'],
  repos: ['/backups/repos*'],
  proxmox: ['/proxmox'],
  'config-file': ['/config-file', '/settings/notifications'],
}

/** What a decision in Review changes: undoing "added" also leaves it ignored. */
export const REVIEW_KEYS = ['/review', '/services', '/monitors', '/machines', '/containers', '/approvals', '/devices', '/widgets/devices', '/pilot', '/ignored']
