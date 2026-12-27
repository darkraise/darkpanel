import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Link } from "react-router"
import { afterEach, describe, expect, test, vi } from "vitest"
import type { Scope } from "@/api/types"
import { unitsDefault, unitsWorst } from "@/modules/m11-fixtures"
import { EvtSource } from "@/test/evt-source"
import { choose, makeChange, makePlan, renderWithProviders, stubFetch, type StubHandler } from "@/test/utils"
import { ServicesPage, type Unit } from "./services-page"

const LIST = "POST /api/v1/hosts/h1/actions/services.unit.list/v1/read"
const AVAILABILITY = "GET /api/v1/hosts/h1/modules/services/availability"

function render(list: StubHandler, hostScope: Scope = "admin", extra: Record<string, StubHandler> = {}, path = "/") {
  stubFetch({ [LIST]: list, [AVAILABILITY]: { body: { module: "services", available: true, reason: null, actions: [] } }, ...extra })
  return renderWithProviders(
    <>
      <Link to="/">Services</Link>
      <ServicesPage hostId="h1" />
    </>,
    { hostScope, path },
  )
}

// followed are the units whose journal is open, null for that of the whole host.
const followed = () => EvtSource.instances.filter((e) => e.url.includes("journal-follow")).map((e) => new URL(e.url, "http://localhost").searchParams.get("unit"))

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("state matrix", () => {
  test("loading shows a skeleton", () => {
    render(() => new Promise(() => {}))
    expect(screen.getByRole("status", { name: "Loading the services" })).toBeTruthy()
  })

  test("error shows what could not be loaded and Retry", async () => {
    let calls = 0
    render(() => (++calls === 1 ? { status: 500, body: { code: "internal", detail: "boom", status: 500 } } : { body: { output: { units: unitsDefault } } }))
    expect(await screen.findByText(/^Couldn't load the services: /)).toBeTruthy()
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }))
    expect(await screen.findByText("nginx.service")).toBeTruthy()
  })

  test("a filter with no match shows No units match and Clear filter", async () => {
    render({ body: { output: { units: unitsDefault } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    await user.type(screen.getByLabelText("Search units"), "zzz")
    expect(screen.getByText("No units match 'zzz'")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Clear filter" }))
    expect(screen.getByText("nginx.service")).toBeTruthy()
  })

  test("the state filter shows the failed units", async () => {
    render({ body: { output: { units: unitsDefault } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    await choose(user, "State", "Failed")
    const rows = screen.getAllByRole("row").slice(1)
    expect(rows.map((r) => within(r).getAllByRole("cell")[0]?.textContent)).toEqual(["fail2ban.service", "postgresql@16-main.service"])
    expect(within(rows[0] as HTMLElement).getByText("Failed")).toBeTruthy()
  })

  test("400 units show 100 at a time, and a 120-character name is truncated with its full name in a tooltip", async () => {
    render({ body: { output: { units: unitsWorst } } })
    const name = unitsWorst[3]?.name ?? ""
    expect(name).toHaveLength(120)
    const cell = await screen.findByText(name)
    expect(screen.getAllByRole("row")).toHaveLength(101)
    expect(screen.getByText("Showing 100 of 400")).toBeTruthy()
    expect(screen.getByText(/^400 of \d+ units$/)).toBeTruthy()
    // Those that failed stand first.
    expect(within(screen.getAllByRole("row")[40] as HTMLElement).getByText("Failed")).toBeTruthy()
    expect(within(screen.getAllByRole("row")[41] as HTMLElement).getByText("Running")).toBeTruthy()
    expect(cell.className).toContain("truncate")
    expect(cell.getAttribute("title")).toBe(name)
  }, 20_000)
})

describe("menus by unit and role", () => {
  test("ssh.service Stop opens ChangeDialog asking the typed phrase ssh.service", async () => {
    const plans: unknown[] = []
    render({ body: { output: { units: unitsDefault } } }, "admin", {
      "POST /api/v1/hosts/h1/actions/services.unit.stop/v1/plan": (call) => {
        plans.push(call.body)
        return { body: makePlan("services.unit.stop", { hostId: "h1", confirmation: "ssh.service" }) }
      },
    })
    const user = userEvent.setup()
    await screen.findByText("ssh.service")
    await user.click(screen.getByRole("button", { name: "Actions for ssh.service" }))
    await user.click(await screen.findByRole("menuitem", { name: "Stop" }))
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText("Stop ssh.service")).toBeTruthy()
    expect(await within(dialog).findByLabelText("Type ssh.service to confirm")).toBeTruthy()
    expect(plans).toEqual([{ input: { unit: "ssh.service" } }])
  })

  test("change dialog from the unit menu keeps focus", async () => {
    // The menu unmounts once its exit animations finish: a 200 ms one lands
    // its close after the dialog has taken focus, as on a busy device.
    const getAnimations = vi.fn(function (this: HTMLElement) {
      return this.getAttribute("role") === "menu" ? [{ finished: new Promise((r) => setTimeout(r, 200)) }] : []
    })
    Object.defineProperty(HTMLElement.prototype, "getAnimations", { value: getAnimations, configurable: true })
    try {
      render({ body: { output: { units: unitsDefault } } }, "admin", {
        "POST /api/v1/hosts/h1/actions/services.unit.restart/v1/plan": {
          body: makePlan("services.unit.restart", { hostId: "h1", confirmation: "nginx.service" }),
        },
      })
      const user = userEvent.setup()
      await screen.findByText("nginx.service")
      const trigger = screen.getByRole("button", { name: "Actions for nginx.service" })
      await user.click(trigger)
      await user.click(await screen.findByRole("menuitem", { name: "Restart" }))
      const dialog = await screen.findByRole("dialog")
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull())
      expect(getAnimations).toHaveBeenCalled()
      await new Promise((r) => setTimeout(r, 100))
      expect(dialog.contains(document.activeElement)).toBe(true)
      await user.keyboard("{Escape}")
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
      await waitFor(() => expect(document.activeElement).toBe(trigger))
    } finally {
      delete (HTMLElement.prototype as { getAnimations?: unknown }).getAnimations
    }
  })

  const running = { ...(unitsDefault.find((u) => u.name === "cron.service") as Unit) }
  const stopped = { active: "inactive", sub: "dead" }
  const OWN = "Darkpanel manages its own units"
  const MASKED = "Masked on the host"
  test.each<[string, Partial<Unit>, string[]]>([
    ["cron.service", {}, ["View logs", "Stop", "Restart", "Reload", "Disable"]],
    ["cron.service", { ...stopped, enabled: "disabled" }, ["View logs", "Start", "Enable"]],
    ["cron.service", { active: "failed", sub: "failed" }, ["View logs", "Start", "Disable"]],
    ["apt-daily.timer", { sub: "waiting" }, ["View logs", "Stop", "Restart", "Disable"]],
    ["logrotate.service", { ...stopped, enabled: "static" }, ["View logs", "Start", "Enable: Static: no [Install] section in its unit file"]],
    ["cron.service", { ...stopped, load: "masked", enabled: "masked" }, ["View logs", MASKED]],
    ["cron.service", { ...stopped, load: "not-loaded", enabled: "masked" }, ["View logs", MASKED]],
    ["cron.service", { load: "masked", enabled: "masked" }, ["View logs", "Stop", `Restart: ${MASKED}`, `Reload: ${MASKED}`, `Enable: ${MASKED}`]],
    ["run.mount", { sub: "mounted", enabled: "generated" }, ["View logs", "Only services, sockets and timers can be changed"]],
    ["darkpanel-agent.service", {}, ["View logs", OWN]],
  ])("the menu of %s %j offers what fits its state", async (name, change, want) => {
    const unit = { ...running, name, type: name.slice(name.lastIndexOf(".") + 1), ...change }
    render({ body: { output: { units: [unit] } } }, "admin", {}, "/?type=all")
    await userEvent.setup().click(await screen.findByRole("button", { name: `Actions for ${name}` }))
    const items = await screen.findAllByRole("menuitem")
    const said = items.map((i) => {
      const reason = i.querySelector("span span")?.textContent
      return reason === undefined ? i.textContent : `${i.firstElementChild?.firstChild?.textContent ?? ""}: ${reason}`
    })
    expect(said).toEqual(want)
    const off = items.filter((i) => (i.getAttribute("aria-disabled") ?? i.getAttribute("data-disabled")) !== null).map((i) => said[items.indexOf(i)])
    expect(off).toEqual(want.filter((w) => w.includes(": ") || [OWN, MASKED].includes(w) || w.startsWith("Only")))
  })

  test("a viewer sees no menu", async () => {
    render({ body: { output: { units: unitsDefault } } }, "read")
    await screen.findByText("nginx.service")
    expect(screen.queryByRole("button", { name: /^Actions for/ })).toBeNull()
  })

  test("an operator sees no Disable", async () => {
    render({ body: { output: { units: unitsDefault } } }, "operate")
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    await user.click(screen.getByRole("button", { name: "Actions for nginx.service" }))
    const items = (await screen.findAllByRole("menuitem")).map((i) => i.textContent)
    expect(items).toEqual(["View logs", "Stop", "Restart", "Reload"])
  })

  test("View logs opens the unit's journal beside the list, and closing it leads back to the row", async () => {
    EvtSource.instances = []
    render({ body: { output: { units: unitsDefault } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    const trigger = screen.getByRole("button", { name: "Actions for nginx.service" })
    await user.click(trigger)
    await user.click(await screen.findByRole("menuitem", { name: "View logs" }))
    const sheet = await screen.findByRole("dialog", { name: "Logs of nginx.service" })
    expect(within(sheet).queryByLabelText("Unit")).toBeNull()
    await waitFor(() => expect(followed()).toEqual(["nginx.service"]))
    await user.keyboard("{Escape}")
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  })

  test("a start that failed leads to the unit's logs", async () => {
    EvtSource.instances = []
    const failed = "postgresql@16-main.service failed after the start; its logs say why"
    render({ body: { output: { units: unitsDefault } } }, "admin", {
      "POST /api/v1/hosts/h1/actions/services.unit.start/v1/plan": { body: makePlan("services.unit.start", { hostId: "h1" }) },
      "POST /api/v1/hosts/h1/actions/services.unit.start/v1/apply": {
        body: makeChange("services.unit.start", null, { state: "failed", error: { code: "services.unit_failed", message: failed } }),
      },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Actions for postgresql@16-main.service" }))
    await user.click(await screen.findByRole("menuitem", { name: "Start" }))
    const apply = await screen.findByRole("button", { name: "Apply" })
    await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false))
    await user.click(apply)
    expect(await screen.findByText(failed)).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "View logs" }))
    expect(await screen.findByRole("dialog", { name: "Logs of postgresql@16-main.service" })).toBeTruthy()
    await waitFor(() => expect(followed()).toEqual(["postgresql@16-main.service"]))
  })
})

describe("what is listed", () => {
  const mount: Unit = { name: "srv.mount", type: "mount", description: "/srv", load: "loaded", active: "failed", sub: "failed", enabled: "generated" }
  const names = () => screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[0]?.textContent)

  test("services alone, the failed and then the running ones first, and the address keeps the filters", async () => {
    render({ body: { output: { units: [...unitsDefault, mount] } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    expect(names().slice(0, 3)).toEqual(["fail2ban.service", "postgresql@16-main.service", "cron.service"])
    expect(names().slice(-2)).toEqual(["certbot.service", "logrotate.service"])
    expect(screen.getByText("Showing 11 of 11")).toBeTruthy()
    await choose(user, "Type", "Timers")
    expect(names()).toEqual(["apt-daily.timer"])
    // The list gives the focus back a moment after it closed, and would take the typing with it.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Type" })))
    await user.type(screen.getByLabelText("Search units"), "apt")
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/?q=apt&type=timer"))
  })

  test("a link to the page empties the search with the address", async () => {
    render({ body: { output: { units: unitsDefault } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    await user.type(screen.getByLabelText("Search units"), "nginx")
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/?q=nginx"))
    expect(names()).toEqual(["nginx.service"])
    await user.click(screen.getByRole("link", { name: "Services" }))
    await waitFor(() => expect(screen.getByLabelText<HTMLInputElement>("Search units").value).toBe(""))
    expect(names().length).toBeGreaterThan(1)
  })

  test("the address brings a filter back", async () => {
    render({ body: { output: { units: unitsDefault } } }, "admin", {}, "/?q=log&state=Inactive")
    await screen.findByText("logrotate.service")
    expect(names()).toEqual(["logrotate.service"])
    expect(screen.getByLabelText<HTMLInputElement>("Search units").value).toBe("log")
  })

  test("a failed unit of another type is told and shown", async () => {
    render({ body: { output: { units: [...unitsDefault, mount] } } })
    expect(await screen.findByText("3 failed")).toBeTruthy()
    expect(screen.getByText("1 failed unit is of another type.")).toBeTruthy()
    await userEvent.setup().click(screen.getByRole("button", { name: "Show failed units" }))
    expect(names()).toEqual(["fail2ban.service", "postgresql@16-main.service", "srv.mount"])
  })

  test("a search that only another type answers leads there", async () => {
    render({ body: { output: { units: unitsDefault } } })
    const user = userEvent.setup()
    await screen.findByText("nginx.service")
    await user.type(screen.getByLabelText("Search units"), "apt-daily")
    await user.click(screen.getByRole("button", { name: "Search all units" }))
    expect(names()).toEqual(["apt-daily.timer"])
  })

  test("Show more adds the next hundred and leaves the focus at the count at the end", async () => {
    render({ body: { output: { units: unitsWorst.slice(0, 150) } } })
    await userEvent.setup().click(await screen.findByRole("button", { name: "Show more" }))
    expect(document.activeElement?.textContent).toBe("Showing 150 of 150")
  }, 20_000)

  test("Journal opens that of the host, with a field for a unit", async () => {
    EvtSource.instances = []
    render({ body: { output: { units: unitsDefault } } }, "read")
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "Journal" }))
    const sheet = await screen.findByRole("dialog", { name: "Journal" })
    expect(within(sheet).getByLabelText("Unit")).toBeTruthy()
    await waitFor(() => expect(followed()).toEqual([null]))
  })
})
