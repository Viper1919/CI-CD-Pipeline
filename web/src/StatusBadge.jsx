// One badge, one status vocabulary — the same strings the store writes
// (queued/running/passed/failed/skipped/cancelled/errored), styled per status
// in styles.css.
export default function StatusBadge({ status }) {
  return <span className={`badge badge-${status}`}>{status}</span>
}
