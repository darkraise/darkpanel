import { useState } from "react"
import { useUsers } from "./headscale"

// useOwner holds the user that a form asks for. The only one is proposed, or none where there
// is nobody, once the users are read; from then on nothing but a choice changes it.
export function useOwner(hostId: string, none = "") {
  const users = useUsers(hostId)
  const names = (users.data?.users ?? []).map((u) => u.name)
  const [owner, setOwner] = useState<string | null>(null)
  if (owner === null && users.data !== undefined && !users.isFetching) setOwner(names.length === 0 ? none : names.length === 1 ? names[0]! : "")
  const gone = owner !== null && owner !== "" && owner !== none && !names.includes(owner)
  return { users, names, owner: owner ?? "", setOwner, gone: gone ? `${owner} is no longer a user.` : undefined }
}
