// Query keys of the DNS lists other modules load too. A key always goes with the loader named next to
// it, so every page that shows the list shares the cached answer.

/** `listConnections()`: the connected DNS accounts. */
export const dnsConnectionsKey = ['dns', 'connections'] as const

/** `listZones()`: the domains managed in the panel. */
export const dnsZonesKey = ['dns', 'zones'] as const

/** `listAvailableZones()`: the domains of the connected accounts not managed here yet. */
export const dnsAvailableZonesKey = ['dns', 'available-zones'] as const
