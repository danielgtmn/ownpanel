// The names of the panel's areas. The rail, the rows of "All domains", the Add menu, page titles and
// links in text all use these, so an area is called the same everywhere (rules in web/AGENTS.md).
export const AREA = {
  sites: 'Sites',
  dns: 'Domains & DNS',
  redirects: 'Redirects',
  databases: 'Databases',
  mail: 'E-mail',
  settings: 'Settings',
  people: 'People',
  backups: 'Backups',
  activity: 'Activity',
  // Program access comes in one pair: tokens you create and hand to a program, and programs that
  // connected themselves by sending you to sign in.
  tokens: 'Access tokens',
  programs: 'Connected programs',
} as const

// The row of one domain's DNS in its sidebar column: within a domain, the area is just its DNS.
export const DOMAIN_DNS = 'DNS'

// What the Add menu and the header buttons of the lists say. "Add …" creates something; e-mail is
// turned on for a domain that already exists.
export const ADD = {
  site: 'Add site',
  template: 'Add app from a template',
  domain: 'Add domain',
  redirect: 'Add redirect',
  database: 'Add database',
  mail: 'Turn on e-mail',
  token: 'Add token',
  person: 'Add person',
} as const
