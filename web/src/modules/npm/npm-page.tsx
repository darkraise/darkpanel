import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Globe } from "lucide-react"
import { SectionHeader } from "@/components/visual/section-header"
import { TAB_STRIP, useTabStrip } from "@/lib/tab-strip"
import { AccessListsTab } from "./access-lists-tab"
import { CertificatesTab } from "./certificates-tab"
import { InstancePanel } from "./instance-panel"
import { ProxyHostsTab } from "./proxy-hosts-tab"
import { readInstanceStatus } from "./status"
import { npmKey } from "./types"

// NpmPage is /hosts/:hostId/npm: the host's NPM instance, with a warning
// while its admin interface is exposed. A failed status read is reported by
// the Instance panel, which shares the page's query.
export function NpmPage({ hostId }: { hostId: string }) {
  const status = useQuery({ queryKey: npmKey(hostId, "instance.status"), queryFn: () => readInstanceStatus(hostId) })
  const [tab, setTab] = useState("instance")
  const strip = useTabStrip(tab)
  const exposure = status.data?.adminExposure
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader icon={Globe} title="Nginx Proxy Manager" />
      {exposure !== null && exposure !== undefined && (
        <Alert variant="warning" role="status">
          <AlertTitle as="h3">Admin interface exposed</AlertTitle>
          <AlertDescription>{`Published at https://${exposure.hostname}. Remove the exposure when you no longer need it.`}</AlertDescription>
        </Alert>
      )}
      <Tabs value={tab} onValueChange={setTab}>
        <TabsList ref={strip} aria-label="Nginx Proxy Manager" className={TAB_STRIP}>
          <TabsTrigger value="instance">Instance</TabsTrigger>
          <TabsTrigger value="proxyhosts">Proxy hosts</TabsTrigger>
          <TabsTrigger value="accesslists">Access lists</TabsTrigger>
          <TabsTrigger value="certificates">Certificates</TabsTrigger>
        </TabsList>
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
