const RELOADED = 'farranest.reloaded'

/**
 * Loads a part of the app that travels on its own. After Farranest updates, a page from before asks for files that
 * no longer exist: reloading brings the new ones, and the route survives in the hash. Once at most, so that a
 * file that can't load doesn't reload the page forever.
 */
export async function importChunk<T>(load: () => Promise<T>): Promise<T> {
  try {
    return await load()
  } catch (err) {
    const up = await fetch('./', { method: 'HEAD', cache: 'no-store' }).then(
      (r) => r.ok,
      () => false,
    )
    if (!up || Date.now() - Number(sessionStorage.getItem(RELOADED)) < 10_000) throw err
    sessionStorage.setItem(RELOADED, String(Date.now()))
    location.reload()
    return new Promise(() => {})
  }
}
