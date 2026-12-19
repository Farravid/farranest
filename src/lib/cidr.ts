/** The network an interface address belongs to: "192.0.2.10/24" → "192.0.2.0/24". Anything else comes back as it is. */
export function subnetOf(cidr: string): string {
  const m = /^(\d+)\.(\d+)\.(\d+)\.(\d+)\/(\d+)$/.exec(cidr)
  if (!m) return cidr
  const bits = Number(m[5])
  if (bits > 32) return cidr
  const ip = m.slice(1, 5).reduce((a, o) => a * 256 + Number(o), 0)
  const mask = bits === 0 ? 0 : (0xffffffff << (32 - bits)) >>> 0
  const net = (ip & mask) >>> 0
  return `${net >>> 24}.${(net >>> 16) & 255}.${(net >>> 8) & 255}.${net & 255}/${bits}`
}
