import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Globe } from "lucide-react"
import { SectionHeader } from "@/components/visual/section-header"
import type { Status } from "@/components/visual/status"
import { TAB_STRIP, useTabStrip } from "@/lib/tab-strip"
import { AccessListsTab } from "./access-lists-tab"
import { CertificatesTab } from "./certificates-tab"
import { InstancePanel } from "./instance-panel"
import { ProxyHostsTab } from "./proxy-hosts-tab"
import { readInstanceStatus } from "./status"
import { npmKey, type InstanceStatus } from "./types"

function pillOf(s: InstanceStatus): { status: Status; label: string } {
  if (!s.deployed) return { status: "off", label: "Not installed" }
  return s.running ? { status: "ok", label: "Running" } : { status: "error", label: "Stopped" }
}

// NpmPage is /hosts/:hostId/npm: the host's NPM instance, with a warning
// while its admin interface is exposed. A failed status read is reported by
// the Instance panel, which shares the page's query.
export function NpmPage({ hostId }: { hostId: string }) {
  const status = useQuery({ queryKey: npmKey(hostId, "instance.status"), queryFn: () => readInstanceStatus(hostId) })
  const [tab, setTab] = useState("instance")
  const strip = useTabStrip(tab)
  const exposure = status.data?.adminExposure
  const absent = status.data?.deployed === false
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader icon={Globe} title="Nginx Proxy Manager" status={status.data === undefined ? undefined : pillOf(status.data)} />
      {exposure !== null && exposure !== undefined && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h3">Admin interface exposed</AlertTitle>
          <AlertDescription>{`Published at https://${exposure.hostname}. Remove the exposure when you no longer need it.`}</AlertDescription>
        </Alert>
      )}
      {/* Without an instance there is nothing that the lists could hold. The panel keeps its
          place, so that the dialog of a deploy stays open when the instance is there. */}
      <Tabs value={absent ? "instance" : tab} onValueChange={setTab}>
        {!absent && (
          <TabsList ref={strip} aria-label="Nginx Proxy Manager" className={TAB_STRIP}>
            <TabsTrigger value="instance">Instance</TabsTrigger>
            <TabsTrigger value="proxyhosts">Proxy hosts</TabsTrigger>
            <TabsTrigger value="accesslists">Access lists</TabsTrigger>
            <TabsTrigger value="certificates">Certificates</TabsTrigger>
          </TabsList>
        )}
        <TabsContent value="instance">
          <InstancePanel hostId={hostId} />
        </TabsContent>
        <TabsContent value="proxyhosts">
          <ProxyHostsTab hostId={hostId} />
        </TabsContent>
        <TabsContent value="accesslists">
          <AccessListsTab hostId={hostId} />
        </TabsContent>
        <TabsContent value="certificates">
          <CertificatesTab hostId={hostId} />
        </TabsContent>
      </Tabs>
    </div>
  )
}
