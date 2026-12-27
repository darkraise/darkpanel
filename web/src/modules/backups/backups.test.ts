import { expect, test } from "vitest"
import { plansDefault } from "@/modules/m12-fixtures"
import { plansStatus, type BackupPlan } from "./backups"

const plan = (over: Partial<BackupPlan>): BackupPlan => ({ ...(plansDefault[0] as BackupPlan), running: false, enabled: true, ...over })

test("the plans of a host stand as the worst of their last runs", () => {
  const ok = plan({ lastRunState: "succeeded" })
  expect(plansStatus([])).toBeUndefined()
  expect(plansStatus([plan({ lastRunState: undefined })])).toBeUndefined()
  expect(plansStatus([ok, plan({ lastRunState: "failed", enabled: false })])).toEqual({ status: "ok", label: "Last runs succeeded" })
  expect(plansStatus([ok, plan({ lastRunState: "partial" })])).toEqual({ status: "warn", label: "1 of 2 last runs incomplete" })
  expect(plansStatus([ok, plan({ lastRunState: "partial" }), plan({ lastRunState: "failed" })])).toEqual({ status: "error", label: "1 of 3 last runs failed" })
  expect(plansStatus([plan({ lastRunState: "failed" }), plan({ running: true })])?.status).toBe("info")
})
