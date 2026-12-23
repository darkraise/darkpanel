import { useEffect, useRef } from "react"
import { useQuery } from "@tanstack/react-query"
import { readAction } from "@/api/client"
import { DOCKER_ACTION_VERSION, dockerKey, type RegistrySignIn } from "./types"

const REFRESH_MS = 60_000

// useRegistrySignIns reads the registries that a host is signed in to, for an admin. refused
// are those that the image updates name as refusing it: another list of them means that
// one of the sign-ins has another state.
export function useRegistrySignIns(hostId: string, admin: boolean, refused: string[] | undefined) {
  const read = useQuery({
    queryKey: dockerKey(hostId, "registries"),
    queryFn: () => readAction<{ registries: RegistrySignIn[] }>("docker.registry.list", DOCKER_ACTION_VERSION, {}, hostId),
    enabled: admin,
    refetchInterval: REFRESH_MS,
  })
  const { refetch } = read
  const names = refused?.join(" ")
  const last = useRef(names)
  useEffect(() => {
    const before = last.current
    last.current = names
    if (admin && before !== undefined && names !== before) void refetch()
  }, [admin, names, refetch])
  return read
}

export type RegistrySignIns = ReturnType<typeof useRegistrySignIns>
