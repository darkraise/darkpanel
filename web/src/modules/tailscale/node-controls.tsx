import { useState, type FormEvent } from "react"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { useCanOnHost } from "@/session/can"
import { TailscaleChange } from "./tailscale-change"
import { otherControl, type TailscaleStatus } from "./types"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
}

function parseTags(text: string): string[] {
  const tags: string[] = []
  for (const part of text.split(",")) {
    const tag = part.trim()
    if (tag !== "" && !tags.includes(tag)) tags.push(tag)
  }
  return tags
}

// NodeControls logs the node in with an auth key and logs it out, through the
// change dialog. The key is cleared as soon as the change is opened, so it
// lives only in the open change's input. Whoever runs a control server decides on
// the node's network, so only admins name one.
export function NodeControls({ hostId, status }: { hostId: string; status: TailscaleStatus }) {
  const loggedIn = status.self !== null
  const admin = useCanOnHost("admin")
  // The one that the node goes on to name, also once it is logged out there.
  const stored = otherControl(status.controlServer)
  const [authKey, setAuthKey] = useState("")
  // Whether the button was pressed without a key.
  const [tried, setTried] = useState(false)
  const [hostname, setHostname] = useState("")
  const [tags, setTags] = useState("")
  const [loginServer, setLoginServer] = useState("")
  const [pending, setPending] = useState<Pending | null>(null)
  const missing = tried && authKey.trim() === ""

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const key = authKey.trim()
    setTried(key === "")
    if (key === "") return
    const input: Record<string, unknown> = { authKey: key }
    if (hostname.trim() !== "") input.hostname = hostname.trim()
    const advertiseTags = parseTags(tags)
    if (advertiseTags.length > 0) input.advertiseTags = advertiseTags
    if (loginServer.trim() !== "") input.loginServer = loginServer.trim()
    if (loggedIn) input.relogin = true
    setPending({
      action: "tailscale.node.login",
      title: loggedIn ? "Log the node in again" : "Log the node in to the tailnet",
      input,
    })
    setAuthKey("")
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>Node</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-6">
        <form aria-label="Log in" className="flex flex-col gap-4" onSubmit={submit}>
          <div className="flex flex-col gap-2">
            <Label htmlFor="tailscale-auth-key">Auth key</Label>
            <Input
              id="tailscale-auth-key"
              type="password"
              autoComplete="off"
              value={authKey}
              aria-invalid={missing}
              aria-describedby={missing ? "tailscale-auth-key-error" : undefined}
              onChange={(e) => setAuthKey(e.target.value)}
            />
            {missing && (
              <p id="tailscale-auth-key-error" className="text-sm text-destructive-text">
                Enter an auth key
              </p>
            )}
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor="tailscale-hostname">Hostname (optional)</Label>
            <Input id="tailscale-hostname" value={hostname} onChange={(e) => setHostname(e.target.value)} />
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor="tailscale-tags">Tags (comma-separated)</Label>
            <Input id="tailscale-tags" value={tags} onChange={(e) => setTags(e.target.value)} />
          </div>
          {admin && (
            <div className="flex flex-col gap-2">
              <Label htmlFor="tailscale-control-server">Control server (optional)</Label>
              <Input
                id="tailscale-control-server"
                value={loginServer}
                placeholder="https://hs.example.com"
                autoComplete="off"
                aria-describedby="tailscale-control-server-note"
                onChange={(e) => setLoginServer(e.target.value)}
              />
              <p id="tailscale-control-server-note" className="text-xs text-muted-foreground">
                {stored === undefined ? "Empty means Tailscale." : `Empty means ${stored}, or Tailscale for a key of Tailscale.`}
              </p>
            </div>
          )}
          <div>
            <Button type="submit">
              {loggedIn ? "Log in again" : "Log in"}
            </Button>
          </div>
        </form>
        {loggedIn && (
          <div>
            <Button
              variant="outline"
              onClick={() => setPending({ action: "tailscale.node.logout", title: "Log the node out of the tailnet", input: {} })}
            >
              Log out
            </Button>
          </div>
        )}
      </CardContent>
      {pending !== null && (
        <TailscaleChange hostId={hostId} action={pending.action} title={pending.title} input={pending.input} onClose={() => setPending(null)} />
      )}
    </Card>
  )
}
