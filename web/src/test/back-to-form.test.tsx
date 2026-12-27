import type { ReactElement } from "react"
import { screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { expect, test } from "vitest"
import { ImagesTab } from "@/modules/docker/images-tab"
import { NetworksTab } from "@/modules/docker/networks-tab"
import { DeployDialog } from "@/modules/derp/deploy-dialog"
import { AddRule } from "@/modules/firewall/rule-form"
import { AccessListsTab } from "@/modules/npm/access-lists-tab"
import { CertificatesTab } from "@/modules/npm/certificates-tab"
import { ProxyHostsTab } from "@/modules/npm/proxy-hosts-tab"
import { AlertsPage } from "@/pages/alerts"
import { CreateHostDialog } from "@/pages/create-host-dialog"
import { GroupsPage } from "@/pages/groups"
import { InviteUser } from "@/pages/invite-dialog"
import { NotificationsPage } from "@/pages/notifications"
import { UpdateNowButton } from "@/pages/update-now-dialog"
import { UsersPage } from "@/pages/users"
import { makeHost, renderWithProviders, stubFetch, type StubHandler } from "./utils"

interface Form {
  ui: ReactElement
  open: string[] // the names of what leads to the form
  fill: [label: string, text: string][] // the first one is looked at afterwards
  pick?: string // what else has to be chosen
  submit: string
  action: string
}

const REFUSED = { status: 422, body: { type: "about:blank", title: "Invalid input", status: 422, detail: "the agent said no", code: "request.invalid_input" } }
const output = (body: unknown): StubHandler => ({ body: { output: body } })
const READS: Record<string, StubHandler> = {
  "POST /api/v1/actions/core.host.list/v1/read": output({ hosts: [makeHost({ isLocal: true })] }),
  "POST /api/v1/actions/core.group.list/v1/read": output({ groups: [] }),
  "POST /api/v1/actions/core.user.directory/v1/read": output({
    users: [{ id: "u2", username: "noor", role: "member", grants: [], email: "", tailnetLogin: "", state: "active", disabled: false, signIn: ["password"], inviteExpiresAt: null, createdAt: "2026-10-19T08:00:00Z" }],
  }),
  "POST /api/v1/actions/notify.channel.list/v1/read": output({ channels: [] }),
  "POST /api/v1/actions/metrics.alert.list/v1/read": output({ rules: [] }),
  "GET /api/v1/hosts/h1/resources/docker/images": { body: { images: [] } },
  "GET /api/v1/hosts/h1/resources/docker/networks": { body: { networks: [] } },
}

const FORMS: Record<string, Form> = {
  "a firewall rule": { ui: <AddRule hostId="h1" />, open: ["Add rule"], fill: [["To port", "22"], ["Comment", "ssh"]], submit: "Review change", action: "firewall.rule.add" },
  "an image pull": { ui: <ImagesTab hostId="h1" />, open: ["Pull image"], fill: [["Image", "nginx:1.27"]], submit: "Review change", action: "docker.image.pull" },
  "a network": { ui: <NetworksTab hostId="h1" />, open: ["Create network"], fill: [["Name", "shop"]], submit: "Review change", action: "docker.network.create" },
  "an access list": { ui: <AccessListsTab hostId="h1" />, open: ["Add access list"], fill: [["Rules", "allow 10.0.0.0/8"]], submit: "Review change", action: "npm.accesslist.add" },
  "a certificate": { ui: <CertificatesTab hostId="h1" />, open: ["Request certificate"], fill: [["Domains", "a.example.com"]], submit: "Review change", action: "npm.certificate.request" },
  "a proxy host": {
    ui: <ProxyHostsTab hostId="h1" />,
    open: ["Add proxy host"],
    fill: [["Domains", "a.example.com"], ["Forward host", "web"], ["Forward port", "80"]],
    submit: "Review change",
    action: "npm.proxyhost.add",
  },
  "a DERP server": { ui: <DeployDialog onClose={() => undefined} />, open: [], fill: [["DNS name", "derp.example.com"]], pick: "web-1", submit: "Review change", action: "derp.server.deploy" },
  "a host": { ui: <CreateHostDialog entries={[]} />, open: ["Add host"], fill: [["Name", "web-2"]], submit: "Review change", action: "core.host.create" },
  "a host group": { ui: <GroupsPage />, open: ["Create group"], fill: [["Name", "staging"]], submit: "Review change", action: "core.group.create" },
  "an invitation": { ui: <InviteUser onDone={() => undefined} />, open: ["Invite user"], fill: [["Username", "mia"]], submit: "Review change", action: "core.user.invite" },
  "a user's sign-in links": {
    ui: <UsersPage />,
    open: ["Actions for noor", "Edit sign-in links"],
    fill: [["Email", "noor@example.com"]],
    submit: "Review change",
    action: "core.user.set-identity",
  },
  "a notification channel": {
    ui: <NotificationsPage />,
    open: ["Add channel", "Webhook"],
    fill: [["Name", "ops"], ["URL", "https://hooks.example.com/x"]],
    submit: "Review change",
    action: "notify.channel.create",
  },
  "an alert rule": { ui: <AlertsPage />, open: ["New rule"], fill: [["Name", "disk"]], submit: "Review change", action: "metrics.alert.create" },
  "an update": { ui: <UpdateNowButton host={makeHost()} />, open: ["Update now"], fill: [["Version", "1.2.3"]], submit: "Review change", action: "core.update.rollout" },
}

test.each(Object.keys(FORMS))("Back leads from the refused plan of %s to the form as it was filled in", async (name) => {
  const { ui, open, fill, pick, submit, action } = FORMS[name]!
  const calls = stubFetch({
    ...READS,
    ...Object.fromEntries(["", "/hosts/h1"].map((at) => [`POST /api/v1${at}/actions/${action}/v1/plan`, REFUSED])),
    ...Object.fromEntries(["proxyhost", "accesslist", "certificate"].map((k) => [`POST /api/v1/hosts/h1/actions/npm.${k}.list/v1/read`, output({ items: [] })])),
    "GET /api/v1/hosts/h1/modules/firewall/availability": { body: { module: "firewall", available: true, reason: null, actions: [] } },
  })
  const user = userEvent.setup()
  renderWithProviders(ui)
  for (const label of open) {
    const button = await screen.findByRole(/^Edit/.test(label) ? "menuitem" : "button", { name: label })
    await waitFor(() => expect(button.hasAttribute("disabled")).toBe(false))
    await user.click(button)
  }
  if (pick !== undefined) await user.click(await screen.findByLabelText(pick))
  for (const [label, text] of fill) await user.type(await screen.findByLabelText(label), text)
  await user.click(screen.getByRole("button", { name: submit }))
  const refusal = (await screen.findByText(/the agent said no/)).closest<HTMLElement>("[role=dialog]")!
  await user.click(within(refusal).getByRole("button", { name: "Back" }))
  const [label, text] = fill[0]!
  const field = (await screen.findByLabelText(label)) as HTMLInputElement
  expect(field.value).toBe(text)
  expect(screen.queryByText(/the agent said no/)).toBeNull()

  await user.type(field, "x")
  await waitFor(() => expect(field.value).toBe(`${text}x`))
  expect(within(field.closest<HTMLElement>("[role=dialog]")!).getByRole("button", { name: submit })).toBeTruthy()
  expect(calls.filter((c) => c.path.endsWith("/plan"))).toHaveLength(1)
})
