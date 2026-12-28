const WEEK = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun']

/** The weekdays of a systemd calendar (`Mon,Wed`, `Mon..Fri`), or null when some part is not one. */
export function scheduleDays(spec: string): string[] | null {
  const out: string[] = []
  for (const part of spec.toLowerCase().split(/,+/)) {
    const ends = part.split(/\.\./).map((d) => WEEK.indexOf(d))
    const [from, to = from] = ends
    if (ends.length > 2 || from < 0 || to < from) return null
    out.push(...WEEK.slice(from, to + 1))
  }
  return out
}
