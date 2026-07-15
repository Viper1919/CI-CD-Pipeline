// Small display helpers shared by the list and detail pages.

// shortSHA trims a commit to the 7 chars git itself abbreviates to.
export const shortSHA = (sha) => (sha ? sha.slice(0, 7) : '')

// branch strips the refs/heads/ prefix a push ref carries.
export const branch = (ref) => (ref ? ref.replace(/^refs\/heads\//, '') : '')

// duration renders the gap between two timestamps as "42s" / "3m 12s". While
// the run is still going (no finish time) it measures against now, so the value
// ticks up with each poll.
export function duration(startedAt, finishedAt) {
  if (!startedAt) return ''
  const end = finishedAt ? new Date(finishedAt) : new Date()
  const secs = Math.max(0, Math.round((end - new Date(startedAt)) / 1000))
  if (secs < 60) return `${secs}s`
  return `${Math.floor(secs / 60)}m ${secs % 60}s`
}

// when renders a timestamp as a relative age ("5m ago") — what you actually
// want to know on a run list — falling back to the date once it's old news.
export function when(ts) {
  if (!ts) return ''
  const secs = Math.round((Date.now() - new Date(ts)) / 1000)
  if (secs < 60) return 'just now'
  if (secs < 3600) return `${Math.floor(secs / 60)}m ago`
  if (secs < 86400) return `${Math.floor(secs / 3600)}h ago`
  return new Date(ts).toLocaleDateString()
}
