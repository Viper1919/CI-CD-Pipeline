import { getRun } from './api.js'
import { usePoll } from './hooks.js'
import { shortSHA, branch, duration } from './format.js'
import StatusBadge from './StatusBadge.jsx'

export default function RunDetail({ id }) {
  const { data, error } = usePoll(() => getRun(id), [id])

  if (!data) return <p className="muted">{error ? `Cannot load run ${id}: ${error.message}` : 'Loading…'}</p>

  const { run, steps } = data
  return (
    <>
      <p><a href="#/">← all runs</a></p>
      <h1>
        Run #{run.id} {run.job_name && <span className="job-name">{run.job_name}</span>}{' '}
        <StatusBadge status={run.status} />
      </h1>
      <p className="muted">
        {run.repo && <>{run.repo} · {branch(run.ref)} · <span className="mono">{shortSHA(run.commit_sha)}</span> · </>}
        {duration(run.started_at, run.finished_at)}
        {run.exit_code !== null && <> · exit {run.exit_code}</>}
      </p>

      {steps.length === 0 && <p className="muted">No steps recorded yet.</p>}
      {steps.map((s) => <StepCard key={s.id} step={s} />)}
    </>
  )
}

function StepCard({ step }) {
  return (
    <section className="step">
      <header className="step-header">
        <StatusBadge status={step.status} />
        <span className="step-name">{step.name || `step-${step.idx + 1}`}</span>
        <span className="muted mono">{step.image}</span>
        <span className="step-meta muted">
          {duration(step.started_at, step.finished_at)}
          {step.exit_code !== null && step.exit_code !== 0 && ` · exit ${step.exit_code}`}
        </span>
      </header>
      {step.logs
        ? <pre className="logs">{step.logs}</pre>
        : <p className="muted no-logs">{step.status === 'skipped' ? 'Skipped — an earlier step failed.' : 'No output.'}</p>}
    </section>
  )
}
