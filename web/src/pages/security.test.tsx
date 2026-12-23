import { screen, waitFor, within } from "@testing-library/react"
import { expect, test } from "vitest"
import type { Session } from "@/api/types"
import * as fx from "@/modules/baseline-fixtures"
import { adminSession, makeHost, memberSession, renderWithProviders, stubFetch, type StubHandler, type StubResponse } from "@/test/utils"
import { SecurityPage } from "./security"

const HOSTS = "POST /api/v1/actions/core.host.list/v1/read"
const REPORTS = "/api/v1/actions/baseline.report.list/v1/read"
const ok = (output: unknown): StubResponse => ({ body: { output } })
const refused = (status: number, code: string): StubResponse => ({ status, body: { type: "about:blank", title: code, status, detail: code, code } })

function open(hosts: StubHandler, session: Session = adminSession) {
  const calls = stubFetch({ [HOSTS]: hosts, [`POST ${REPORTS}`]: ok({ hosts: fx.fleetUnchecked }) })
  renderWithProviders(<SecurityPage />, { session })
  return calls
}

test.each<[string, StubHandler, Session, said: string]>([
  ["a member without a grant", refused(403, "auth.forbidden"), memberSession(), "An admin can give you access to hosts."],
  ["an admin without a host", ok({ hosts: [] }), adminSession, "Add host"],
])("%s is told what to do, and no reports are asked for", async (_, hosts, session, said) => {
  const calls = open(hosts, session)
  expect(await screen.findByText("No hosts yet")).toBeTruthy()
  expect(screen.getByText(said)).toBeTruthy()
  expect(calls.map((c) => c.path)).not.toContain(REPORTS)
})

const row = async (name: string) => within((await screen.findByRole("link", { name })).closest("tr")!)

test("a host that is offline and was never checked says both", async () => {
  open(ok({ hosts: [makeHost({ id: "build-1" }), makeHost({ id: "build-2", online: false })] }))
  expect((await row("build-2")).getByText("Offline, never checked")).toBeTruthy()
  expect((await row("build-1")).getByText("Not checked yet")).toBeTruthy()
})

test("the reports show also when the hosts cannot be listed", async () => {
  open(refused(503, "unavailable"))
  await waitFor(async () => expect((await row("build-2")).getByText("Not checked yet")).toBeTruthy())
})
