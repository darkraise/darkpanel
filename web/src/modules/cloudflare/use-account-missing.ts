import { useQuery } from "@tanstack/react-query"
import { readAction } from "@/api/client"
import { CLOUDFLARE_ACTION_VERSION, cloudflareKey, type CloudflareAccountStatus } from "./types"

// useAccountMissing tells whether no Cloudflare account is connected. The lists of
// tunnels and hostnames do not say so: they hold what Darkpanel has stored.
export function useAccountMissing(): boolean {
  const account = useQuery({
    queryKey: cloudflareKey("account"),
    queryFn: () => readAction<CloudflareAccountStatus>("cloudflare.account.get", CLOUDFLARE_ACTION_VERSION, {}),
  })
  return account.data?.connected === false
}
