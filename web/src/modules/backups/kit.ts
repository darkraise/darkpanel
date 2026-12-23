import { request } from "@/api/client"
import type { RecoveryKit } from "./backups"

export const KEEP = "Store this outside Darkpanel; without it the backups cannot be read."

// revealKit asks the host for a repository's recovery kit. The API client asks
// for an authenticator code first when the session needs one.
export async function revealKit(hostId: string, destination: string): Promise<RecoveryKit> {
  const answer = await request<{ value: RecoveryKit }>(
    "POST",
    `/api/v1/hosts/${encodeURIComponent(hostId)}/actions/backups.repo.reveal/v1/reveal`,
    { input: { destination } },
  )
  return answer.value
}

export function kitText(hostName: string, kit: RecoveryKit): string {
  return [
    `Recovery kit of ${hostName}`,
    KEEP,
    ...(kit.caution === undefined ? [] : [kit.caution]),
    "",
    `Location: ${kit.location}`,
    `Password: ${kit.password === "" ? "unchanged; Reveal in Darkpanel shows it" : kit.password}`,
    `Restore command: ${kit.restoreCommand}`,
    `Also needed: ${kit.alsoNeeded}`,
    `restic version: ${kit.resticVersion}`,
    "",
  ].join("\n")
}
