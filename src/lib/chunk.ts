const FAILED = 'farranest.failed'

export class ChunkError extends Error {
  /** The hub doesn't answer. Otherwise it's the file: after an update, only reloading the page brings the new one. */
  offline: boolean
  constructor(offline: boolean, cause: unknown) {
    super('a part of the app could not be loaded', { cause })
    this.offline = offline
  }
}

/**
 * Loads a part of the app that travels on its own. After Farranest updates, a page from before asks for files that
 * no longer exist: reloading brings the new ones, and the route survives in the hash. Not twice for the same part,
 * so that one that can't load doesn't reload the page forever, and never with `stay`: what loads over a page can't
 * throw away what is being written in it.
 */
export async function importChunk<T>(name: string, load: () => Promise<T>, stay = false): Promise<T> {
  try {
    const part = await load()
    if (sessionStorage.getItem(FAILED) === name) sessionStorage.removeItem(FAILED)
    return part
  } catch (err) {
    const up = await fetch('./', { method: 'HEAD', cache: 'no-store' }).then(
      (r) => r.ok,
      () => false,
    )
    if (!up || stay || sessionStorage.getItem(FAILED) === name) throw new ChunkError(!up, err)
    sessionStorage.setItem(FAILED, name)
    location.reload()
    return new Promise(() => {})
  }
}
