import { Component, lazy, Suspense, type ComponentType, type ReactNode } from 'react'
import { importChunk } from '../lib/chunk'
import { ErrorState } from './ui'

// React keeps a failed import forever. Each is made anew once its error has been shown: earlier, React would take the
// new one for the same attempt and never show the error.
const renew: (() => void)[] = []

/** A component whose code is fetched the first time it shows. `stay`: it shows over a page, which must not be reloaded. */
export function lazyNamed<M, K extends keyof M & string>(load: () => Promise<M>, name: K, stay = false) {
  const make = () =>
    lazy(async () => {
      try {
        return { default: (await importChunk(name, load, stay))[name] as ComponentType<object> }
      } catch (err) {
        renew.push(() => (Part = make()))
        throw err
      }
    })
  let Part = make()
  return ((props: object) => <Part {...props} />) as unknown as M[K]
}

interface Props {
  /** While the code arrives. */
  wait?: ReactNode
  /** Where it is shown: an error ends when this changes. */
  at?: string
  /** Instead of an error in place, when there is no place to show it. */
  onError?: (err: unknown) => void
  children: ReactNode
}

export class Lazy extends Component<Props, { failed: boolean }> {
  state = { failed: false }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  componentDidUpdate(prev: Props) {
    if (this.state.failed && prev.at !== this.props.at) this.setState({ failed: false })
  }

  componentDidCatch(err: unknown) {
    renew.splice(0).forEach((f) => f())
    this.props.onError?.(err)
  }

  render() {
    if (this.state.failed) return this.props.onError ? null : <ErrorState onRetry={() => location.reload()} />
    return <Suspense fallback={this.props.wait}>{this.props.children}</Suspense>
  }
}
