import { expect, test } from "vitest"
import { MISSING } from "@/test/missing-programs"
import { absence, isNotInstalled, tailscaleState } from "./not-installed"

test("the page knows every sentence by which an agent says that a program is missing", () => {
  expect(isNotInstalled(MISSING.firewall)).toBe(true)
  expect(absence(MISSING.firewall)).toBe("Not installed")
  expect(absence(MISSING.docker)).toBe("Not installed or not running")
  expect(tailscaleState(MISSING.tailscale)).toBe("missing")
})

test("an older agent's sentence about UFW still counts, and other reasons do not", () => {
  expect(isNotInstalled("install UFW: /usr/sbin/ufw is missing")).toBe(true)
  for (const reason of [null, "install iptables: /usr/sbin/iptables is missing", "UFW 0.30 is older than 0.35", "docker: the Docker daemon is not reachable on /var/run/docker.sock"]) {
    expect(absence(reason)).toBeNull()
  }
})
