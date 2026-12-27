export type Read<T> = (signal: AbortSignal) => Promise<T>
export type Lane = <T>(read: Read<T>, outer: AbortSignal) => Promise<T>

// lane runs reads that many hosts answer, at most limit at once. A place is free again
// when its read settles, takes longer than timeoutMs, which is the error of timedOut, or
// is cancelled.
export function lane(limit: number, timeoutMs: number, timedOut: string): Lane {
  let active = 0
  const waiting: (() => void)[] = []
  const acquire = () => {
    if (active < limit) {
      active++
      return Promise.resolve()
    }
    return new Promise<void>((resolve) => waiting.push(resolve))
  }
  const release = () => {
    const next = waiting.shift()
    if (next === undefined) active--
    else next()
  }
  return <T>(read: Read<T>, outer: AbortSignal) =>
    acquire().then(
      () =>
        new Promise<T>((resolve, reject) => {
          const ctl = new AbortController()
          let done = false
          const settle = (finish: () => void) => {
            if (done) return
            done = true
            clearTimeout(timer)
            outer.removeEventListener("abort", onAbort)
            release()
            finish()
          }
          const onAbort = () => settle(() => (ctl.abort(), reject(outer.reason)))
          const timer = setTimeout(() => settle(() => (ctl.abort(), reject(new Error(timedOut)))), timeoutMs)
          if (outer.aborted) return onAbort()
          outer.addEventListener("abort", onAbort)
          read(ctl.signal).then(
            (value) => settle(() => resolve(value)),
            (err: unknown) => settle(() => reject(err)),
          )
        }),
    )
}
