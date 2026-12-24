/// <reference types="node" />
import { readFileSync } from "node:fs"

// MISSING is what the agent says of each module on a host without the program that the
// module needs. The agent's own tests hold it to these sentences.
export const MISSING = JSON.parse(readFileSync("../internal/core/coretest/missing-programs.json", "utf8")) as Record<
  "databases" | "docker" | "firewall" | "headscale" | "stacks" | "tailscale",
  string
>
