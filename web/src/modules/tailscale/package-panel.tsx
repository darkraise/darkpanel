import { useState } from "react"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { TailscaleChange } from "./tailscale-change"

// InstallTailscale installs the package on a host that has none.
export function InstallTailscale({ hostId }: { hostId: string }) {
  const [installing, setInstalling] = useState(false)
  return (
    <>
      <Button onClick={() => setInstalling(true)}>Install Tailscale</Button>
      <TailscaleChange hostId={hostId} action="tailscale.package.install" title="Install Tailscale" input={installing ? {} : null} onClose={() => setInstalling(false)} />
    </>
  )
}

// PackagePanel updates the package on a host whose tailscaled answers.
export function PackagePanel({ hostId }: { hostId: string }) {
  const [updating, setUpdating] = useState(false)
  return (
    <Card>
      <CardHeader>
        <CardTitle>Package</CardTitle>
      </CardHeader>
      <CardContent>
        <Button variant="outline" onClick={() => setUpdating(true)}>
          Update Tailscale
        </Button>
      </CardContent>
      <TailscaleChange hostId={hostId} action="tailscale.package.update" title="Update Tailscale" input={updating ? {} : null} onClose={() => setUpdating(false)} />
    </Card>
  )
}
