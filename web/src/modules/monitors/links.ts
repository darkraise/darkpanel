// The addresses that other pages lead to, apart from what the module's own pages
// load. DELETED_HOST stands for the monitors whose host was deleted.
export const DELETED_HOST = "deleted"

export const monitorPath = (id: string) => `/monitors/${encodeURIComponent(id)}`
export const placePath = (id: string) => `/monitors?place=${encodeURIComponent(id || DELETED_HOST)}`
