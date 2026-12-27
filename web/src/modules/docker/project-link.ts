// projectSearch is the address, on the Docker page, of the card of the project called name.
export const projectSearch = (name: string) => `?${new URLSearchParams({ tab: "projects", project: name }).toString()}`
