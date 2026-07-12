import { useEffect, useState } from 'react'

// Polling is the frontend's whole data strategy for now: runs and logs are
// written to Postgres as jobs execute, so refetching every couple of seconds
// approximates live updates without a streaming channel. When the engine grows
// live log streaming, this is the seam to replace (SSE/WebSocket).
const POLL_MS = 2000

// usePoll fetches immediately, then refetches on an interval. A stale response
// from an unmounted component is dropped via the `alive` flag. On a failed
// refetch the last good data is kept (and the error surfaced alongside), so a
// transient API blip doesn't blank the page.
export function usePoll(fetcher, deps) {
  const [data, setData] = useState(null)
  const [error, setError] = useState(null)

  useEffect(() => {
    let alive = true
    const tick = () =>
      fetcher().then(
        (d) => { if (alive) { setData(d); setError(null) } },
        (e) => { if (alive) setError(e) },
      )
    tick()
    const id = setInterval(tick, POLL_MS)
    return () => { alive = false; clearInterval(id) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)

  return { data, error }
}

// useRoute is a hash router small enough to not be a router: '#/runs/7' is the
// run detail page, everything else is the run list. Hash-based so the built
// app can be served as static files with no server-side route handling.
export function useRoute() {
  const [hash, setHash] = useState(window.location.hash)

  useEffect(() => {
    const onChange = () => setHash(window.location.hash)
    window.addEventListener('hashchange', onChange)
    return () => window.removeEventListener('hashchange', onChange)
  }, [])

  const m = hash.match(/^#\/runs\/(\d+)$/)
  return m ? { page: 'run', id: Number(m[1]) } : { page: 'list' }
}
