import type { Review } from "./databases"

// The changes an instance's menu and sheet ask for without a form.

export const startOf = (name: string): Review => ({ action: "databases.instance.start", title: `Start ${name}`, input: { name }, done: `${name} started` })

export const stopOf = (name: string): Review => ({
  action: "databases.instance.stop",
  title: `Stop ${name}`,
  input: { name },
  done: `${name} stopped`,
  note: "Whatever uses its databases loses its connection until it is started again.",
})

export const restartOf = (name: string): Review => ({
  action: "databases.instance.restart",
  title: `Restart ${name}`,
  input: { name },
  done: `${name} restarted`,
  note: "Its connections drop while it restarts.",
})

export const updateOf = (name: string): Review => ({ action: "databases.instance.update", title: `Update ${name}`, input: { name }, done: `${name} updated` })

export const resetOf = (instance: string, user: string): Review => ({
  action: "databases.user.reset-password",
  title: `Reset the password of ${user}`,
  input: { name: instance, user },
  done: `Password of ${user} reset`,
  passwordOf: { instance, user },
})

export const deleteVolumeOf = (volume: string): Review => ({
  action: "databases.volume.delete",
  title: "Delete the kept data volume",
  input: { volume },
  done: `${volume} deleted`,
})
