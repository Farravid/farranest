/** The server's limit (internal/httpapi/h_serviceimage.go). */
export const MAX_IMAGE = 256 * 1024

/** What to show a file as, by its content, whatever its name says. The browser tells raster formats apart itself. */
export function shownAs(bytes: Uint8Array): string {
  const starts = (sig: number[], at = 0) => sig.every((b, i) => bytes[at + i] === b)
  if (starts([0x89, 0x50, 0x4e, 0x47])) return 'image/png'
  if (starts([0xff, 0xd8, 0xff])) return 'image/jpeg'
  if (starts([0x52, 0x49, 0x46, 0x46]) && starts([0x57, 0x45, 0x42, 0x50], 8)) return 'image/webp'
  return 'image/svg+xml'
}

/** A data: address (the CSP allows no blob:) that the browser has managed to draw; rejects when it can't. */
export async function readImage(file: Blob): Promise<string> {
  const bytes = new Uint8Array(await file.arrayBuffer())
  const src = await new Promise<string>((ok, no) => {
    const r = new FileReader()
    r.onload = () => ok(r.result as string)
    r.onerror = () => no(r.error)
    r.readAsDataURL(new Blob([bytes], { type: shownAs(bytes) }))
  })
  await new Promise((ok, no) => {
    const img = new Image()
    img.onload = ok
    img.onerror = no
    img.src = src
  })
  return src
}
