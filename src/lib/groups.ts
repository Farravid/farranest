// Same order as catalog.Groups in internal/catalog.
// The server sends group names in the reader's language; older rows may keep the Spanish ones.
const GROUP_ORDER = ['Media', 'Photos & files', 'Smart home', 'Local AI', 'Tools', 'Network', 'Security', 'Infrastructure']
const GROUP_ORDER_ES = ['Multimedia', 'Fotos y archivos', 'Domótica', 'IA', 'Herramientas', 'Red', 'Seguridad', 'Infraestructura']

/** Farranest's own groups first in a fixed order; any other name gets GROUP_ORDER.length. */
export function groupRank(g: string) {
  const i = Math.max(GROUP_ORDER.indexOf(g), GROUP_ORDER_ES.indexOf(g))
  return i >= 0 ? i : GROUP_ORDER.length
}
