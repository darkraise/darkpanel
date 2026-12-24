import { ApiError } from "@/api/client"

// The host answered that a program is not there or does not run, though with a 5xx
// status: the next answer is the same.
const NOT_THERE = new Set(["tailscale.unavailable", "docker.engine_unavailable"])

// retryRead decides whether a failed read is tried again. A refused request (4xx)
// fails the same way when retried, so only network and server failures are.
export const retryRead = (failures: number, error: Error) =>
  failures < 2 && !(error instanceof ApiError && ((error.status >= 400 && error.status < 500) || NOT_THERE.has(error.code)))
