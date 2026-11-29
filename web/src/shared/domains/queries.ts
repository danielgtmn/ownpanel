// Query keys of the domain checks, for tests that fill in an answer before rendering.
export const domainCheckKey = (domain: string) => ['domain-status', domain] as const
export const serverAddressesKey = ['server-addresses'] as const
