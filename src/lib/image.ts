/** A container image without its digest and tag. */
export const imageBase = (image: string) => image.replace(/@sha256:[0-9a-f]+$/, '').replace(/:[^/:]+$/, '')

/** The tag an image reference names, or ''. A registry port is not a tag. */
export const imageTag = (image: string) => /:([^/:]+)$/.exec(image.replace(/@.*$/, ''))?.[1] ?? ''
