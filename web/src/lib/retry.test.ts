import { expect, test } from "vitest"
import { ApiError } from "@/api/client"
import { retryRead } from "./retry"

test.each<[string, Error, boolean]>([
  ["a lost connection", new ApiError(0, "network", "unreachable"), true],
  ["a server failure", new ApiError(502, "agent.unreachable", "no answer"), true],
  ["a refusal", new ApiError(409, "module.unavailable", "unavailable"), false],
  ["a host without Tailscale", new ApiError(503, "tailscale.unavailable", "Tailscale unavailable"), false],
  ["a host without Docker", new ApiError(503, "docker.engine_unavailable", "Docker Engine unavailable"), false],
])("a read that failed with %s", (_, error, again) => {
  expect(retryRead(0, error)).toBe(again)
  expect(retryRead(2, error)).toBe(false)
})
