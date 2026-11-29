// What stands in for the app password in the examples; the person puts in one of their own.
export const APP_PASSWORD_PLACEHOLDER = '<app password>'

// The command that adds the mailbox to Claude Code.
export function claudeCommand(url: string): string {
  return `claude mcp add --transport http mail ${url} --header "Authorization: Bearer ${APP_PASSWORD_PLACEHOLDER}"`
}

// The setting most other programs (Cursor, Claude Desktop with a configuration file, …) take.
export function programSettings(url: string): string {
  return JSON.stringify(
    { mcpServers: { mail: { type: 'http', url, headers: { Authorization: `Bearer ${APP_PASSWORD_PLACEHOLDER}` } } } },
    null,
    2,
  )
}
