/** The last second, local time, of a day picked in a date field (`2026-07-10`). */
export function endOfDay(day: string): Date {
  return new Date(`${day}T23:59:59`)
}

export function sameDay(a: string, b: string): boolean {
  return new Date(a).toDateString() === new Date(b).toDateString()
}
