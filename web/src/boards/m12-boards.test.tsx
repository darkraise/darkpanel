import { screen, within } from "@testing-library/react"
import { describe, expect, test } from "vitest"
import { renderWithProviders, stubFetch } from "@/test/utils"
import { App } from "@/app"
import { locationRefusal } from "@/modules/m12-fixtures"

const signedOut = {
  status: 401,
  body: { type: "about:blank", title: "Authentication required", status: 401, detail: "log in first", code: "auth.required" },
}

const STATES = [
  "UI-1 Destinations: empty",
  "UI-1 Destinations: default",
  "UI-1 Destinations: hosts to act on",
  "UI-1 Destinations: deleted with its hosts given up",
  "UI-1 Destinations: S3 form",
  "UI-1 Destinations: SFTP form with key",
  "UI-1 Destinations: newer credentials on a host",
  "UI-1 Destinations: credentials withheld from a host",
  "UI-1 Destinations: test results",
  "UI-2 Backups: no repository",
  "UI-2 Backups: repository setup",
  "UI-2 Backups: repository to set up again",
  "UI-2 Backups: recovery kit",
  "UI-2 Backups: no plans",
  "UI-2 Backups: default",
  "UI-2 Backups: running",
  "UI-2 Backups: failed run",
  "UI-2 Backups: snapshot browser",
  "UI-2 Backups: snapshots of two hosts",
  "UI-2 Backups: incomplete snapshots",
  "UI-2 Backups: unconfirmed database snapshots",
  "UI-2 Backups: restored copies",
  "UI-2 Backups: loading and error",
  "UI-2 Backups: worst case",
  "UI-3 Plan form: default",
  "UI-3 Plan form: invalid schedule",
  "UI-3 Plan form: fewer snapshots kept",
  "UI-4 Restore: copy",
  "UI-4 Restore: in place files",
  "UI-4 Restore: in place database",
  "UI-4 Restore: incomplete volume",
  "UI-4 Restore: unconfirmed database",
  "UI-4 Restore: reading the snapshot",
  "UI-4 Restore: superuser rights",
  "UI-4 Restore: dump refused",
  "UI-4 Restore: review of a database",
  "UI-4 Restore: failed load",
  "UI-4 Restore: no space",
  "UI-4 Restore: running",
  "UI-4 Restore: finished",
  "UI-5 Databases: Docker missing",
  "UI-5 Databases: empty",
  "UI-5 Databases: default",
  "UI-5 Databases: unhealthy",
  "UI-5 Databases: instance sheet",
  "UI-5 Databases: password shown once",
  "UI-5 Databases: password already shown",
  "UI-5 Databases: stopped instance sheet",
  "UI-5 Databases: auto-update window",
  "UI-5 Databases: remove an instance",
  "UI-6 Stacks: Docker missing",
  "UI-6 Stacks: empty",
  "UI-6 Stacks: default",
  "UI-6 Stacks: behind",
  "UI-6 Stacks: edit",
  "UI-6 Stacks: delete",
  "UI-6 Stacks: deploying",
  "UI-6 Stacks: restricted refusal",
  "UI-6 Stacks: trusted",
  "UI-6 Stacks: worst case",
  "UI-7 Docker updates: never checked",
  "UI-7 Docker updates: all current",
  "UI-7 Docker updates: updates available",
  "UI-7 Docker updates: unknown reasons",
  "UI-7 Docker updates: auto-update set",
]

describe("M12 boards", () => {
  test("renders every board state", async () => {
    stubFetch({ "GET /api/v1/auth/session": signedOut })
    renderWithProviders(<App />, { path: "/__boards/m12" })
    // The boards chunk loads lazily, which takes seconds on a slow CI runner.
    const regions = await screen.findAllByRole("region", {}, { timeout: 10_000 })
    // A list in a dialog is a region of its own, with a name and no heading.
    const states = regions.filter((r) => r.hasAttribute("aria-labelledby"))
    expect(states.map((r) => within(r).getByRole("heading", { level: 2 }).textContent)).toEqual(STATES)

    const standing = screen.getByRole("region", { name: "UI-1 Destinations: hosts to act on" })
    for (const line of ["Repository of app-2 is elsewhere", "Newer credentials on db-1", "Credentials out of date on mail-1", "Newer credentials on 2 hosts"]) {
      expect(within(standing).getByText(line)).toBeTruthy()
    }
    expect(within(standing).getAllByRole("link", { name: "Set up again on web-1" })).toHaveLength(2)
    const withheld = screen.getByRole("region", { name: "UI-1 Destinations: credentials withheld from a host" })
    expect(within(withheld).getByRole("checkbox", { name: "db-1" }).getAttribute("aria-invalid")).toBe("true")
    expect(within(withheld).getByText(/^sent to db-1 no more/)).toBeTruthy()
    const again = screen.getByRole("region", { name: "UI-2 Backups: repository to set up again" })
    expect(within(again).getAllByRole("button", { name: "Set up again" }).length).toBeGreaterThan(1)
    expect(within(again).getByText("Under another name")).toBeTruthy()
    expect(within(again).getByText(locationRefusal)).toBeTruthy()
    const setup = screen.getByRole("region", { name: "UI-2 Backups: repository setup" })
    expect(within(setup).getByRole("button", { name: "Use an existing repository with its recovery kit" })).toBeTruthy()
    expect(within(setup).getByText(/^There is no repository named web-1 at the destination\./)).toBeTruthy()

    const tests = screen.getByRole("region", { name: "UI-1 Destinations: test results" })
    for (const word of ["Reachable", "Unauthorised", "Host key mismatch", "Unreachable"]) {
      expect(within(tests).getByText(new RegExp(`^${word}:`))).toBeTruthy()
    }
    const sftp = screen.getByRole("region", { name: "UI-1 Destinations: SFTP form with key" })
    expect(within(sftp).getByRole("button", { name: "Copy public key" })).toBeTruthy()

    const worst = screen.getByRole("region", { name: "UI-2 Backups: worst case" })
    expect(within(worst).getByText("Showing 6 of 200 plans")).toBeTruthy()
    expect(within(worst).getByText("Showing 6 of 500 snapshots")).toBeTruthy()
    expect(within(worst).getByRole("button", { name: "Show more" })).toBeTruthy()

    expect(within(worst).getByText("Showing 6 of 12 restored copies")).toBeTruthy()

    const shared = screen.getByRole("region", { name: "UI-2 Backups: snapshots of two hosts" })
    expect(within(shared).getAllByText("Other host")).toHaveLength(1)
    const incomplete = screen.getByRole("region", { name: "UI-2 Backups: incomplete snapshots" })
    expect(within(incomplete).getAllByText("Incomplete")).toHaveLength(2)
    const rebuilt = screen.getByRole("region", { name: "UI-2 Backups: unconfirmed database snapshots" })
    expect(within(rebuilt).getAllByText("Not confirmed complete")).toHaveLength(2)
    const unconfirmed = screen.getByRole("region", { name: "UI-4 Restore: unconfirmed database" })
    expect(within(unconfirmed).queryByRole("radio", { name: "Restore in place" })).toBeNull()
    const kits = screen.getByRole("region", { name: "UI-2 Backups: recovery kit" })
    expect(within(kits).getAllByRole("textbox", { name: "Password" })).toHaveLength(1)

    const invalid = screen.getByRole("region", { name: "UI-3 Plan form: invalid schedule" })
    expect(within(invalid).getByRole("textbox", { name: "Schedule" }).getAttribute("aria-invalid")).toBe("true")
    const fewer = screen.getByRole("region", { name: "UI-3 Plan form: fewer snapshots kept" })
    expect(within(fewer).getByText("The next run removes what this no longer keeps. An undo does not bring it back.")).toBeTruthy()

    const inplace = screen.getByRole("region", { name: "UI-4 Restore: in place files" })
    expect(within(inplace).getByRole("radio", { name: "Restore in place" }).getAttribute("aria-checked")).toBe("true")
    expect(within(inplace).getByText(/first takes a pre-restore snapshot/)).toBeTruthy()

    const rights = screen.getByRole("region", { name: "UI-4 Restore: superuser rights" })
    expect(within(rights).getAllByRole("checkbox", { name: "Restore with superuser rights" }).map((c) => c.getAttribute("aria-checked"))).toEqual(["false", "true", "false", "false"])
    expect(within(rights).getByText("Nothing was changed. The database's own users may not load 332 of its objects.")).toBeTruthy()
    const reviews = screen.getByRole("region", { name: "UI-4 Restore: review of a database" })
    expect(within(reviews).getAllByRole("list", { name: "Planned changes" })).toHaveLength(4)
    expect(within(reviews).getByText(/^every statement of the dump runs as the superuser of instance shop-db/)).toBeTruthy()
    const failed = screen.getByRole("region", { name: "UI-4 Restore: failed load" })
    for (const text of [/^users app and web may not load this dump/, /held the load up for 2 minutes/, /^the restore was cut off and its load/, /gained rights over the whole instance/]) {
      expect(within(failed).getByText(text)).toBeTruthy()
    }

    const docker = screen.getByRole("region", { name: "UI-5 Databases: Docker missing" })
    expect(within(docker).getByText("Install Docker to use databases")).toBeTruthy()
    expect(within(docker).queryByRole("button")).toBeNull()
    const sheet = screen.getByRole("region", { name: "UI-5 Databases: instance sheet" })
    for (const mark of ["Superuser", "Temporary, made by a restore"]) expect(within(sheet).getByText(mark)).toBeTruthy()

    const stacksWorst = screen.getByRole("region", { name: "UI-6 Stacks: worst case" })
    expect(within(stacksWorst).getByText("50+ behind")).toBeTruthy()
    expect(within(stacksWorst).getByText("Showing 6 of 50 commits")).toBeTruthy()
    const refusal = screen.getByRole("region", { name: "UI-6 Stacks: restricted refusal" })
    expect(within(refusal).getAllByRole("row")).toHaveLength(5)

    const unknown = screen.getByRole("region", { name: "UI-7 Docker updates: unknown reasons" })
    for (const reason of ["needs registry sign-in", "registry sign-in refused", "registry sign-in lacks access", "not found", "rate limited", "unreachable", "Docker cannot read the image", "Docker cannot read the container"]) {
      expect(within(unknown).getByText(`Unknown: ${reason}`)).toBeTruthy()
    }
    const never = screen.getByRole("region", { name: "UI-7 Docker updates: never checked" })
    expect(within(never).getByText("Not checked yet")).toBeTruthy()
    expect(within(never).getByRole("button", { name: "Check now" })).toBeTruthy()
  }, 15_000)
})
