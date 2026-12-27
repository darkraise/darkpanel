import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useSearchParams } from "react-router"
import { Spinner } from "darkraise-ui/components/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { SquareTerminal } from "lucide-react"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { SectionHeader } from "@/components/visual/section-header"
import { filesKey } from "./files"
import { FilesView } from "./files-view"
import type { OpenSurface } from "./terminal"
import { TerminalView } from "./terminal-view"

// ConsolePage is the console tab: a terminal on the host and its files
// (UI-5). The host page shows the off state while the module is off. A
// link carrying ?path= opens on the files.
export function ConsolePage({ hostId, openSurface }: { hostId: string; openSurface?: OpenSurface }) {
  const [params] = useSearchParams()
  const [tab, setTab] = useState(params.has("path") ? "files" : "terminal")
  // The terminal mounts only once its tab shows, as mounting asks the code
  // and opens a shell; from then on it stays mounted while Files shows, so
  // switching tabs keeps the shell.
  const [terminalShown, setTerminalShown] = useState(tab === "terminal")
  // Files keeps an open editor and a running upload in the same way.
  const [filesShown, setFilesShown] = useState(tab === "files")
  const client = useQueryClient()
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const host = hosts.data?.hosts.find((h) => h.id === hostId)
  return (
    <div className="flex flex-col gap-4">
      <SectionHeader icon={SquareTerminal} title="Console" />
      <Tabs
        value={tab}
        onValueChange={(v) => {
          setTab(v)
          if (v === "terminal") setTerminalShown(true)
          else if (filesShown) void client.invalidateQueries({ queryKey: filesKey(hostId) })
          else setFilesShown(true)
        }}
      >
        <TabsList aria-label="Console">
          <TabsTrigger value="terminal">Terminal</TabsTrigger>
          <TabsTrigger value="files">Files</TabsTrigger>
        </TabsList>
        <TabsContent value="terminal" forceMount>
          {!terminalShown ? null : host === undefined ? (
            <Spinner aria-label="Loading the host" />
          ) : (
            <TerminalView
              hostId={hostId}
              hostName={host.name}
              online={host.online}
              reported={host.modules.some((m) => m.id === "console")}
              openSurface={openSurface}
            />
          )}
        </TabsContent>
        <TabsContent value="files" forceMount>
          {filesShown && <FilesView hostId={hostId} />}
        </TabsContent>
      </Tabs>
    </div>
  )
}
