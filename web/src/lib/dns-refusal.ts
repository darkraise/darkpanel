import type { Failure } from "./change-failure"

// The API hides what is behind an answer of 500 and above, so these have words here.
const PROVIDER: Record<string, string> = {
  "cloud.auth_failed": "Cloudflare rejected the stored token. Connect the account again.",
  "cloud.permission_missing": "The stored token may not do this. It needs Zone Read and DNS: Edit for this domain.",
  "cloud.rate_limited": "Cloudflare was asked too often. Try again in 5 minutes.",
  "cloud.unavailable": "Cloudflare did not answer. Try again.",
  "cloud.uncertain_outcome": "Cloudflare did not say whether it stored the change. Open the change to check.",
}

// failureText is what to say of a refused or failed change of a DNS record.
export const failureText = ({ code, cause = "", message }: Pick<Failure, "code" | "cause" | "message">) => PROVIDER[cause] ?? PROVIDER[code] ?? message

// ownText is what the page of the failed change itself says: it sends nobody to itself.
export const ownText = (failure: Pick<Failure, "code" | "cause" | "message">) => failureText(failure).replace(" Open the change to check.", "")

// inWords gives err the words for what the provider answered, if there are any, and
// answers it.
export function inWords(err: unknown): unknown {
  if (err instanceof Error && "code" in err) err.message = PROVIDER[String(err.code)] ?? err.message
  return err
}
