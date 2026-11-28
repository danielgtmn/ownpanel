import { describe, expect, it } from 'vitest'
import {
  branchChoices,
  cleanFolder,
  gitHostSteps,
  initialBranch,
  previewsSummary,
  repositoryKey,
  runAuthor,
  runStatus,
  sourceProblem,
  type Run,
  type SiteSource,
} from './source.ts'

const source = (patch: Partial<SiteSource>): SiteSource => ({
  kind: 'github',
  repository: 'acme/site',
  branch: 'main',
  publish_on_push: true,
  folder: '',
  status: 'linked',
  linked_by: 'root',
  linked_at: '2026-11-26T10:00:00Z',
  pull_request_previews: true,
  fork_previews: false,
  ...patch,
})

describe('sourceProblem', () => {
  it('is quiet when linked', () => {
    expect(sourceProblem(source({}))).toBeNull()
  })
  it('explains every other state', () => {
    expect(sourceProblem(source({ status: 'connection_missing' }))).toMatch(/connection .* was removed/)
    expect(sourceProblem(source({ status: 'suspended', account: 'acme' }))).toMatch(/paused on GitHub for acme/)
    expect(sourceProblem(source({ status: 'repository_missing' }))).toMatch(/no longer see/)
    expect(sourceProblem(source({ status: 'unchecked', problem: 'GitHub did not answer in time' }))).toBe(
      "Couldn't check the repository: GitHub did not answer in time",
    )
    expect(sourceProblem(source({ status: 'unchecked' }))).toBe("Couldn't check the repository right now.")
  })
})

describe('branches', () => {
  const list = { branches: ['dev', 'main', 'release/2.0'], default_branch: 'main', truncated: false }
  it('puts the current and default branch first, without duplicates', () => {
    expect(branchChoices(list, 'release/2.0')).toEqual(['release/2.0', 'main', 'dev'])
    expect(branchChoices(list)).toEqual(['main', 'dev', 'release/2.0'])
  })
  it('preselects the current branch while it exists', () => {
    expect(initialBranch(list, 'dev')).toBe('dev')
    expect(initialBranch(list, 'gone')).toBe('main')
    expect(initialBranch({ branches: ['x'], default_branch: 'main', truncated: false })).toBe('x')
    expect(initialBranch({ branches: [], default_branch: 'main', truncated: false })).toBe('')
  })
})

it('keys repositories by installation and id', () => {
  expect(repositoryKey({ installation_id: 3, id: 7 })).toBe('3:7')
  expect(repositoryKey({ installation_id: 3, repository_id: 7 })).toBe('3:7')
})

const run = (patch: Partial<Run>): Run => ({
  id: '1',
  site: 'blog',
  trigger: 'push',
  status: 'queued',
  repository: 'acme/site',
  ref: 'refs/heads/main',
  branch: 'main',
  commit: '6113728f27ae82c7b1a177c8d03f9e96e0adf246',
  short_commit: '6113728',
  message: 'Fix the header',
  author_name: 'Ann Author',
  author_login: 'ann',
  created_at: '2026-11-26T10:00:00Z',
  ...patch,
})

describe('runs', () => {
  it('names every status', () => {
    expect(runStatus(run({}))).toEqual({ label: 'Waiting', tone: 'neutral' })
    expect(runStatus(run({ status: 'succeeded' })).tone).toBe('positive')
    expect(runStatus(run({ status: 'failed' })).tone).toBe('warning')
    expect(runStatus(run({ status: 'skipped' })).label).toBe('Replaced by a newer build')
  })
  it('names the author', () => {
    expect(runAuthor(run({}))).toBe('Ann Author (ann)')
    expect(runAuthor(run({ author_name: 'ann' }))).toBe('ann')
    expect(runAuthor(run({ author_name: '', author_login: undefined, pusher: 'bob' }))).toBe('bob')
  })
})

describe('sources linked by address', () => {
  it('explains what to do next', () => {
    expect(sourceProblem(source({ kind: 'git', transport: 'ssh', status: 'not_checked' }))).toMatch(/Add the deploy key/)
    expect(sourceProblem(source({ kind: 'git', transport: 'https', status: 'not_checked' }))).toMatch(/Check access/)
    expect(
      sourceProblem(source({ kind: 'git', server: 'codeberg.org', status: 'host_key_changed', new_host_key: 'SHA256:x' })),
    ).toMatch(/^codeberg.org now shows a different server key/)
    expect(sourceProblem(source({ kind: 'git', status: 'access_failed', problem: 'codeberg.org did not answer in time' }))).toBe(
      "Couldn't reach the repository: codeberg.org did not answer in time",
    )
  })
  it('names where to add the key at common hosts', () => {
    expect(gitHostSteps('github.com').key).toMatch(/Deploy keys/)
    expect(gitHostSteps('gitlab.example.org').notify).toMatch(/Secret token/)
    expect(gitHostSteps('bitbucket.org').key).toMatch(/Access keys/)
    expect(gitHostSteps('codeberg.org').notify).toMatch(/application\/json/)
    expect(gitHostSteps(undefined).key).toMatch(/Deploy keys/)
  })
})

describe('previews of pull requests', () => {
  const linked: SiteSource = {
    kind: 'github',
    repository: 'acme/website',
    branch: 'main',
    publish_on_push: true,
    folder: '',
    status: 'linked',
    linked_by: 'root',
    linked_at: '2026-11-26T10:00:00Z',
    pull_request_previews: true,
    fork_previews: false,
  }

  it('sums up which pull requests get previews', () => {
    expect(previewsSummary(linked)).toBe('Pull requests: previews')
    expect(previewsSummary({ ...linked, fork_previews: true })).toBe('Pull requests: previews, also from forks')
    expect(previewsSummary({ ...linked, pull_request_previews: false })).toBe('Pull requests: no previews')
  })
})

describe('cleanFolder', () => {
  it('accepts folders inside the repository in their plain form', () => {
    expect(cleanFolder('')).toEqual({ folder: '' })
    expect(cleanFolder(' . ')).toEqual({ folder: '' })
    expect(cleanFolder('apps/web')).toEqual({ folder: 'apps/web' })
    expect(cleanFolder('./apps/web/')).toEqual({ folder: 'apps/web' })
    expect(cleanFolder('packages/my.app_v2')).toEqual({ folder: 'packages/my.app_v2' })
  })
  it('refuses folders the panel would refuse', () => {
    const bad = ['/etc', '../x', 'apps/../x', 'apps//web', '-rf', 'apps/-x', 'a b', 'apps/$(id)', '.git', 'ä']
    for (const folder of [...bad, 'a/'.repeat(8) + 'a']) {
      expect(cleanFolder(folder)).toHaveProperty('error')
    }
  })
})
