// A database as the panel shows it (internal/panel/databases.go).
export type DatabaseStatus = {
  state: string
  ready: boolean
  message?: string
  restarts: number
  since?: string
  memory_used_bytes?: number
}

export type DatabaseData = {
  used_bytes: number
  limit_bytes: number
  max_limit_bytes?: number
}

// Vars maps a variable of the app to a connection field (see FIELDS in rules.ts).
export type DatabaseLink = {
  site: string
  vars: Record<string, string>
  created_at: string
}

// How clients elsewhere reach a database that is reachable from outside.
export type DatabaseOutside = {
  host: string
  port: number
  url: string
  // Empty: everyone may connect.
  allow: string[]
  ca?: string
  // Asks to download the certificate authority again (it is renewed or was replaced).
  ca_notice?: string
  // Why it can't be reached from outside right now (the server no longer offers it).
  problem?: string
}

export type DatabaseConnection = {
  url: string
  host: string
  port: number
  user: string
  password?: string
  database: string
  outside?: DatabaseOutside
}

export type Database = {
  name: string
  engine: string
  engine_label: string
  major: string
  owner?: string
  state: 'creating' | 'ready' | 'failed'
  message?: string
  status?: DatabaseStatus
  data?: DatabaseData
  memory_bytes: number
  links: DatabaseLink[]
  connection: DatabaseConnection
  // Only in the answer that created the database or made a new password.
  password?: string
  problems?: string[]
  can_change: boolean
  can_set_limits: boolean
  // This server can make databases reachable from outside.
  public_offered: boolean
  // Whether it can is not known right now (the server didn't answer).
  public_unknown?: boolean
  created_at: string
}

export type DatabaseEngine = {
  name: string
  label: string
  majors: string[]
}

export type DatabaseList = {
  databases: Database[]
  engines: DatabaseEngine[]
  offered: boolean
  default_data_mb: number
  max_data_mb: number
}

export type NewDatabase = {
  name: string
  engine: string
  major: string
  data_mb: number
}

export type DatabaseBackup = {
  target: string
  target_name: string
  backup: string
  backup_time: string
  bytes: number
}

export type DatabaseBackups = {
  backups: DatabaseBackup[]
  problems: { target: string; target_name: string; error: string }[]
}
