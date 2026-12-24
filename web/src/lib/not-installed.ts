// isNotInstalled tells whether a module is unavailable for want of its program
// alone. The agent then says "install UFW: /usr/sbin/ufw is missing".
export const isNotInstalled = (reason: string | null) => reason !== null && /^install \S+: \S+ is missing$/.test(reason)
