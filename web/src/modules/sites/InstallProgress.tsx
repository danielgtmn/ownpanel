import { hrefFor } from '../../shared/routing/index.ts'
import { ArrowLeftIcon } from '../../shared/ui/index.ts'
import { installSteps, templatesHref, type InstallStep, type TemplateInstallState } from './templates.ts'

const statusText: Record<InstallStep['status'], string> = {
  done: 'Done',
  current: 'In progress',
  waiting: 'Waiting',
  failed: 'Failed',
}

function StepMark({ status }: { status: InstallStep['status'] }) {
  return (
    <span className="install-step-mark" data-status={status} aria-hidden="true">
      {status === 'done' ? (
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3">
          <path d="M20 6 9 17l-5-5" />
        </svg>
      ) : status === 'failed' ? (
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3">
          <path d="M18 6 6 18M6 6l12 12" />
        </svg>
      ) : null}
    </span>
  )
}

function Steps({ install }: { install: TemplateInstallState }) {
  return (
    <ol className="install-steps">
      {installSteps(install).map((step) => (
        <li key={step.key} data-status={step.status}>
          <StepMark status={step.status} />
          <span className="install-step-text">
            <span>
              {step.label}
              <span className="visually-hidden"> ({statusText[step.status]})</span>
            </span>
            {step.hint ? <span className="muted install-step-hint">{step.hint}</span> : null}
          </span>
        </li>
      ))}
    </ol>
  )
}

/** Shown on the site's page while an app is being set up from a template. */
export function InstallProgress({ install }: { install: TemplateInstallState }) {
  const name = install.template_name || 'The app'
  return (
    <div className="install-progress" role="status" aria-live="polite">
      <p className="install-progress-title">
        <strong>Setting up {name}</strong>
      </p>
      <Steps install={install} />
      <p className="muted install-progress-note">
        You can leave this page; setting up goes on. If a step fails, everything is removed again and the reason is
        shown here.
      </p>
    </div>
  )
}

/** The page of a site whose setting up failed: what was added is gone, and why. */
export function InstallFailed({ install }: { install: TemplateInstallState }) {
  const name = install.template_name || 'The app'
  return (
    <>
      <a className="inline-link" href={hrefFor('sites')}>
        <ArrowLeftIcon />
        All sites
      </a>
      <div className="empty-state install-failed" data-tone="danger" role="alert">
        <h1>{name} couldn't be set up</h1>
        <p className="muted">{install.message ?? `A step failed, so ${install.site} was removed again.`}</p>
        <Steps install={install} />
        {install.template_name ? (
          <a className="inline-link" href={templatesHref(install.template)}>
            Try again
          </a>
        ) : null}
      </div>
    </>
  )
}
