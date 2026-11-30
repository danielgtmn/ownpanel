import { encodeSegment, request } from '../../shared/api/index.ts'
import { hrefWithQuery } from '../../shared/routing/index.ts'
import type { Site } from './types.ts'

/** A ready-made app that is set up in one step: the app, its databases and their connection. */
export type AppTemplate = {
  id: string
  name: string
  summary: string
  category: string
  website: string
  /** A license identifier; "LicenseRef-…" for one without an official identifier. */
  license: string
  image: string
  port: number
  user?: string
  memory_mb?: number
  databases: TemplateDatabase[]
  inputs: TemplateInput[]
  /** The app uses its own address, so it needs a domain. */
  needs_domain: boolean
  icon_url: string
  /** What it is and the first steps after setting it up (Markdown, shown with headings, lists and bold text, never as HTML). */
  readme: string
}

export type TemplateDatabase = {
  name: string
  engine: string
  engine_label: string
  major: string
}

export type TemplateInput = {
  name: string
  label: string
  help?: string
  kind: 'text' | 'email' | 'password'
  required: boolean
  default?: string
}

export type TemplateInstall = { site: Site; databases: string[] }

/**
 * How far setting up an app from a template got. The answer to adding it comes once the site and its
 * databases exist; the databases then start (the first time their image is fetched, which takes a few
 * minutes), are connected to the app and its first build starts. If a step fails, everything is removed
 * again and `message` says why (kept for a day).
 */
export type TemplateInstallState = {
  site: string
  template: string
  template_name: string
  state: 'installing' | 'failed'
  step: 'site' | 'databases' | 'links' | 'build'
  message?: string
  databases: { name: string; state?: 'creating' | 'ready' | 'failed'; message?: string }[]
  started_at: string
  updated_at: string
}

export function templateInstallKey(site: string) {
  return ['sites', site, 'install'] as const
}

export function getTemplateInstall(site: string, signal?: AbortSignal): Promise<TemplateInstallState> {
  return request<TemplateInstallState>(`/sites/${encodeSegment(site)}/install`, { signal })
}

export type InstallStep = { key: string; label: string; status: 'done' | 'current' | 'waiting' | 'failed'; hint?: string }

const STEP_ORDER = ['site', 'databases', 'links', 'build'] as const

/** The steps of setting up an app, as shown while it runs. */
export function installSteps(install: TemplateInstallState): InstallStep[] {
  const at = STEP_ORDER.indexOf(install.step)
  const status = (step: (typeof STEP_ORDER)[number]): InstallStep['status'] => {
    const i = STEP_ORDER.indexOf(step)
    if (i < at) return 'done'
    if (i > at) return 'waiting'
    return install.state === 'failed' ? 'failed' : 'current'
  }
  const steps: InstallStep[] = [{ key: 'site', label: 'Add the site and its settings', status: status('site') }]
  if (install.databases.length > 0) {
    for (const db of install.databases) {
      let s = status('databases')
      if (s === 'current' && db.state === 'ready') s = 'done'
      if (s === 'current' && db.state === 'failed') s = 'failed'
      steps.push({
        key: `db-${db.name}`,
        label: `Start the database ${db.name}`,
        status: s,
        hint:
          s === 'current'
            ? 'The first time, its software is downloaded. This can take a few minutes.'
            : s === 'failed'
              ? db.message
              : undefined,
      })
    }
    steps.push({ key: 'links', label: 'Connect the app to its databases', status: status('links') })
  }
  steps.push({ key: 'build', label: 'Start the first build', status: status('build') })
  return steps
}

export const templatesKey = ['templates'] as const

export function listTemplates(signal?: AbortSignal): Promise<AppTemplate[]> {
  return request<AppTemplate[]>('/templates', { signal })
}

export function installTemplate(
  id: string,
  body: { site: string; domain: string; inputs: Record<string, string> },
): Promise<TemplateInstall> {
  return request<TemplateInstall>(`/templates/${encodeSegment(id)}/install`, {
    method: 'POST',
    body,
  })
}

/** The catalog (`#/sites?templates=1`) and one template's form (`#/sites?templates=<id>`). */
export function templatesHref(id?: string): string {
  return hrefWithQuery(['sites'], { templates: id ?? '1' })
}

const CATEGORIES: Record<string, string> = {
  analytics: 'Analytics',
  automation: 'Automation',
  content: 'Content',
  dev: 'Development',
  monitoring: 'Monitoring',
  productivity: 'Productivity',
  security: 'Security',
  other: 'Other',
}

export function categoryLabel(category: string): string {
  return CATEGORIES[category] ?? category
}

/** The categories the templates are in, in the order of the list above. */
export function categoriesOf(templates: AppTemplate[]): string[] {
  const used = new Set(templates.map((t) => t.category))
  return [...Object.keys(CATEGORIES).filter((c) => used.has(c)), ...[...used].filter((c) => !(c in CATEGORIES))]
}

/** A license as people read it: "LicenseRef-Sustainable-Use" is "Sustainable Use". */
export function licenseLabel(license: string): string {
  const ref = license.match(/^LicenseRef-(.+)$/)
  return ref ? ref[1].replace(/-/g, ' ') : license
}

const EMAIL = /^[^@\s]+@[^@\s]+\.[^@\s]+$/
export const MIN_TEMPLATE_PASSWORD = 8

/** What is wrong with a value of an input, or null. */
export function inputError(input: TemplateInput, value: string): string | null {
  const v = input.kind === 'password' ? value : value.trim()
  if (!v.trim()) return input.required && !input.default ? `Enter ${input.label.toLowerCase()}.` : null
  if (input.kind === 'email' && !EMAIL.test(v)) return 'Enter an e-mail address like name@example.com.'
  if (input.kind === 'password' && [...v].length < MIN_TEMPLATE_PASSWORD) {
    return `Use at least ${MIN_TEMPLATE_PASSWORD} characters.`
  }
  return null
}

/** The names of the databases installing creates for a site. */
export function databaseNames(template: AppTemplate, site: string): string[] {
  return template.databases.map((db) => `${site || '<name>'}-${db.name}`)
}

/** The user an app's template chose, as people read it: "10001:10001" is "User 10001, group 10001". */
export function userText(user: string): string {
  const [uid, gid] = user.split(':')
  return gid ? `User ${uid}, group ${gid} (set by its template)` : user
}

/** A block of a template's notes: the few kinds of Markdown they use. */
export type ReadmeBlock =
  | { kind: 'heading'; text: string }
  | { kind: 'paragraph'; text: string }
  | { kind: 'list'; ordered: boolean; items: string[] }

/** Splits a template's notes into headings, paragraphs and lists; everything else stays text. */
export function readmeBlocks(markdown: string): ReadmeBlock[] {
  const blocks: ReadmeBlock[] = []
  for (const chunk of markdown.replace(/\r\n/g, '\n').split(/\n{2,}/)) {
    const lines = chunk.split('\n').filter((line) => line.trim())
    if (lines.length === 0) continue
    const heading =
      lines.length === 1 ? (lines[0].match(/^#{1,6}\s+(.*)$/) ?? lines[0].match(/^\*\*([^*]+)\*\*$/)) : null
    if (heading) {
      blocks.push({ kind: 'heading', text: heading[1].trim() })
      continue
    }
    const ordered = lines.every((line) => /^\s*\d+\.\s/.test(line))
    const bullets = lines.every((line) => /^\s*[-*]\s/.test(line))
    if (ordered || bullets) {
      blocks.push({ kind: 'list', ordered, items: lines.map((line) => line.replace(/^\s*(\d+\.|[-*])\s+/, '')) })
      continue
    }
    blocks.push({ kind: 'paragraph', text: lines.join(' ') })
  }
  return blocks
}

/** Inline parts of a line: plain text, `code`, **strong** and *emphasis*. */
export type ReadmeInline = { kind: 'text' | 'code' | 'strong' | 'em'; text: string }

export function readmeInline(text: string): ReadmeInline[] {
  const out: ReadmeInline[] = []
  const re = /`([^`]+)`|\*\*([^*]+)\*\*|\*([^*]+)\*/g
  let last = 0
  for (const m of text.matchAll(re)) {
    if (m.index > last) out.push({ kind: 'text', text: text.slice(last, m.index) })
    if (m[1] != null) out.push({ kind: 'code', text: m[1] })
    else if (m[2] != null) out.push({ kind: 'strong', text: m[2] })
    else out.push({ kind: 'em', text: m[3] })
    last = m.index + m[0].length
  }
  if (last < text.length) out.push({ kind: 'text', text: text.slice(last) })
  return out
}
