import { listRuns } from './api.js'
import { usePoll } from './hooks.js'
import { shortSHA, branch, duration, when } from './format.js'
import StatusBadge from './StatusBadge.jsx'

export default function RunList() {
  const { data, error } = usePoll(listRuns, [])

  if (!data) return <p className="muted">{error ? `Cannot reach the API: ${error.message}` : 'Loading…'}</p>

  return (
    <>
      <h1>Runs</h1>
      {error && <p className="warn">Refresh failing ({error.message}) — showing last known state.</p>}
      {data.runs.length === 0 ? (
        <p className="muted">
          No runs yet. Trigger one with a push (webhook → worker) or the CLI runner.
        </p>
      ) : (
        <table className="runs">
          <thead>
            <tr>
              <th>#</th><th>Status</th><th>Job</th><th>Repo</th><th>Branch</th>
              <th>Commit</th><th>Duration</th><th>Started</th>
            </tr>
          </thead>
          <tbody>
            {data.runs.map((r) => (
              <tr key={r.id} onClick={() => { window.location.hash = `#/runs/${r.id}` }}>
                <td className="mono">{r.id}</td>
                <td><StatusBadge status={r.status} /></td>
                <td>{r.job_name || <span className="muted">—</span>}</td>
                <td>{r.repo || <span className="muted">local</span>}</td>
                <td>{branch(r.ref)}</td>
                <td className="mono">{shortSHA(r.commit_sha)}</td>
                <td>{duration(r.started_at, r.finished_at)}</td>
                <td>{when(r.started_at || r.created_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  )
}
