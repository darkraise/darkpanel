import { act, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { describe, expect, test, vi } from "vitest"
import { HOSTS_QUERY_KEY } from "@/api/client"
import type { Scope } from "@/api/types"
import { formatDay } from "@/lib/format"
import * as fx from "@/modules/baseline-fixtures"
import { expectNoAxeViolations } from "@/test/a11y"
import { makeHost, renderWithProviders } from "@/test/utils"
import type { Item } from "./baseline"
import { Decisions, FindingView } from "./finding-view"
import type { Finding, Report } from "./types"

const NOW = Date.parse(fx.baselineNow)

function itemOf(report: Report, id: string, title?: string): Item {
  const check = report.checks.find((c) => c.id === id)!
  return { check, finding: check.findings.find((f) => title === undefined || f.title === title) }
}

const show = (item: Item, scope: Scope = "admin", of: Report = fx.reportDefault) => renderWithProviders(<FindingView item={item} of={of} now={NOW} />, { hostScope: scope })

// section is what stands under a heading of the sheet.
const section = (title: string) => within(screen.getByRole("heading", { level: 3, name: title }).parentElement!)
const headings = () => screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent)
const values = () => section("What was read").getAllByRole("listitem").map((l) => l.textContent)
// ground is what stands under the headings that every sheet has.
const ground = () => ["What is expected", "Why it matters"].map((title) => section(title).getByRole("paragraph").textContent)

describe("a finding", () => {
  test("says what was read, what is expected, why it matters and what to do, with the way there", async () => {
    const { container } = show(itemOf(fx.reportDefault, "ssh.password"))
    expect(headings()).toEqual(["What was read", "What is expected", "Why it matters", "What to do"])
    expect(ground()).toEqual(["Keys only, or SSH open to chosen addresses only", "Programs try passwords on every public SSH port all day. One weak or reused password is enough."])
    expect(values()).toEqual(["passwordauthentication yes", "kbdinteractiveauthentication no", "port 22/tcp open", "anna password", "deploy password"])
    const todo = section("What to do")
    expect(todo.getByText(/^Add a key/).textContent).toBe("Add a key for each account and try it. Then open Edit hardening and turn off Password login.")
    expect(todo.getAllByText(/hardening$|login$/, { selector: "strong" }).map((s) => s.textContent)).toEqual(["Edit hardening", "Password login"])
    expect(todo.getByRole("link", { name: "Open Users and SSH" }).getAttribute("href")).toBe("/hosts/h1/users")
    expect(todo.getByText("Checked 3 h ago. Press Check now after a repair.")).toBeTruthy()
    await expectNoAxeViolations(container)
  })

  test("names in full what it is about, and shows the command for it", () => {
    show(itemOf(fx.reportDefault, "net.rp-filter"))
    expect(values()[0]).toBe("interface eth0")
    expect(section("What to do").getByRole("group", { name: "Turn the check on" }).textContent).toContain("sudo sysctl -p /etc/sysctl.d/90-rp-filter.conf")
    expect(section("What to do").queryByRole("link")).toBeNull()
  })

  test("has an expected value of its own where it brings one", () => {
    const { check, finding } = itemOf(fx.reportDefault, "net.rp-filter")
    show({ check, finding: { ...finding!, expected: "2" } })
    expect(section("What is expected").getByText("2")).toBeTruthy()
  })

  test.each<[Scope, check: string, starts: string, link: boolean, last: string]>([
    ["read", "ports.no-login-service", "An operator can do this: In Compose", false, "Checked 3 h ago."],
    ["read", "kernel.ptrace", "An admin can do this: Set", false, "Checked 3 h ago."],
    ["operate", "kernel.ptrace", "An admin can do this: Set", false, "Checked 3 h ago. Press Check now after a repair."],
    ["operate", "ports.no-login-service", "In Compose", true, "Checked 3 h ago. Press Check now after a repair."],
  ])("tells a caller with the scope %s who can do what %s asks for", (scope, id, starts, link, last) => {
    show(itemOf(fx.reportMember, id), scope)
    const todo = section("What to do")
    const [, first, ...rest] = [...screen.getByRole("heading", { name: "What to do" }).parentElement!.children].map((c) => c.textContent)
    expect(first?.startsWith(starts)).toBe(true)
    expect([todo.queryByRole("link") !== null, rest[rest.length - 1]]).toEqual([link, last])
  })

  test("on the controller's own host names an admin, as no member is an operator there", async () => {
    const { client } = show(itemOf(fx.reportMember, "ports.no-login-service"), "read")
    act(() => client.setQueryData(HOSTS_QUERY_KEY, { hosts: [makeHost({ id: "h1", scope: "read", isLocal: true })] }))
    expect(await screen.findByText(/^An admin can do this: In Compose/)).toBeTruthy()
  })

  test("of a unit's program names the file to admins alone", () => {
    const { unmount } = show(itemOf(fx.reportMember, "files.root-runs-writable"), "operate")
    expect(values()).toEqual(["unit backup.service", "owner deploy", "mode 0755"])
    expect(screen.getByText("An admin can see which file.")).toBeTruthy()
    unmount()
    show(itemOf(fx.reportDefault, "files.root-runs-writable"))
    expect(values()[1]).toBe("path /opt/backup/run.sh")
    expect(screen.queryByText("An admin can see which file.")).toBeNull()
  })

  test("of anything else hides no file, and does not say so", () => {
    show(itemOf(fx.reportMember, "ports.no-login-service"), "read")
    expect(values()[0]).toBe("port 6379/tcp")
    expect(screen.queryByText("An admin can see which file.")).toBeNull()
  })

  test("on a revoked host asks for no new check", () => {
    show(itemOf(fx.reportRevoked, "kernel.ptrace"), "admin", fx.reportRevoked)
    expect(section("What to do").getByText("Checked 9 d ago.")).toBeTruthy()
  })

  test("the last check could not confirm says why and when it was seen", () => {
    show(itemOf(fx.reportUnconfirmed, "ports.no-login-service"))
    const notice = screen.getByText(`The last check could not look again: The host did not answer in time. Last seen ${formatDay("2026-12-21T10:22:00Z")}.`)
    expect(notice.closest<HTMLElement>("[data-variant]")!.dataset.variant).toBe("warning")
    expect(screen.queryByText(/^There may be more/)).toBeNull()
  })

  test("of a check that saw only a part says that there may be more", () => {
    show(itemOf(fx.reportReopened, "files.setuid-unowned"))
    expect(section("What was read").getByText("There may be more: The search did not end in /home and /var/tmp.")).toBeTruthy()
  })
})

describe("an acceptance", () => {
  test("stands at the end, with its reason", () => {
    show(itemOf(fx.reportDefault, "docker.socket-mount"))
    expect(headings()[4]).toBe("Accepted")
    expect(section("Accepted").getByText(/^By mia on .+ until .+2027$/)).toBeTruthy()
    expect(section("Accepted").getByText(/^Traefik reads the labels/)).toBeTruthy()
  })

  test("that ended says why at the top", () => {
    show(itemOf(fx.reportReopened, "docker.socket-mount"))
    expect(screen.getByText(/^The acceptance by mia ended on .+: its last day passed$/)).toBeTruthy()
    expect(headings()).not.toContain("Accepted")
  })

  test.each<[string, Finding, string[]]>([
    ["an open finding", itemOf(fx.reportDefault, "ssh.password").finding!, ["Accept…"]],
    ["an accepted one", itemOf(fx.reportDefault, "docker.socket-mount").finding!, ["Withdraw", "Change…"]],
    ["one whose acceptance ended", itemOf(fx.reportReopened, "docker.socket-mount").finding!, ["Accept…"]],
  ])("of %s has the decisions %j", async (_, finding, names) => {
    const onAccept = vi.fn()
    const onWithdraw = vi.fn()
    renderWithProviders(<Decisions finding={finding} onAccept={onAccept} onWithdraw={onWithdraw} />)
    const buttons = screen.getAllByRole("button")
    expect(buttons.map((b) => b.textContent)).toEqual(names)
    for (const b of buttons) await userEvent.setup().click(b)
    expect([onAccept.mock.calls.length, onWithdraw.mock.calls.length]).toEqual([1, names.length - 1])
  })
})

describe("a check without a finding", () => {
  test.each<[string, Item, first: string, text: string]>([
    ["that passed", itemOf(fx.reportDefault, "kernel.log"), "What was read", "kernel.dmesg_restrict 1"],
    ["that is unknown", { check: itemOf(fx.reportUnknown, "files.setuid-unowned").check }, "Why it is unknown", "The host did not answer in time."],
    ["that is unknown in part", { check: itemOf(fx.reportReopened, "files.setuid-unowned").check }, "Why it is unknown", "The search did not end in /home and /var/tmp."],
    ["that does not apply", itemOf(fx.reportDefault, "net.redirects"), "Why it does not apply", "UFW is off on this host."],
  ])("%s", (_, item, first, text) => {
    show(item)
    expect(headings()).toEqual([first, "What is expected", "Why it matters"])
    expect(section(first).getByText(text)).toBeTruthy()
    expect(ground()).toEqual([item.check.expected, item.check.why])
  })
})
