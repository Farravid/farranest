export const NOTE_MAX = 600

/** The text a note's edit starts from, within what the server takes: the labels
 *  go first, because their length depends on the language. */
export const noteDraft = (parts: [string, string][]) => {
  const labelled = parts.map(([k, v]) => `${k}: ${v}`).join('\n')
  return labelled.length <= NOTE_MAX ? labelled : parts.map(([, v]) => v).join('\n').slice(0, NOTE_MAX)
}
