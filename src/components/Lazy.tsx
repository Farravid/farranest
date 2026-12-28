import { Component, lazy, Suspense, type ComponentType, type ReactNode } from 'react'
import { importChunk } from '../lib/chunk'
import { ErrorState } from './ui'

/** A component whose code is fetched the first time it shows. */
export function lazyNamed<M, K extends keyof M>(load: () => Promise<M>, name: K) {
  return lazy(async () => ({ default: (await importChunk(load))[name] as ComponentType<object> })) as unknown as M[K]
}

interface Props {
  /** While the code arrives. */
  wait?: ReactNode
  /** Where it is shown: an error ends when this changes. */
  at?: string
  /** Instead of an error in place, when there is no place to show it. */
  onError?: () => void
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

  componentDidCatch() {
    this.props.onError?.()
  }

  render() {
    // React keeps the failed import, so only a reload tries again.
    if (this.state.failed) return this.props.onError ? null : <ErrorState onRetry={() => location.reload()} />
    return <Suspense fallback={this.props.wait}>{this.props.children}</Suspense>
  }
}
