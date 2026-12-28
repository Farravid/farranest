/** Puts the values into a translated string. A function replacer keeps `$` in a value as written. */
export function fill(s: string, vars: Record<string, unknown>): string {
  for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, () => String(v))
  return s
}
