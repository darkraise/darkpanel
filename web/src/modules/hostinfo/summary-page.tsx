import type { ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Card, CardContent } from "darkraise-ui/components/card"
import { Activity, Clock, Cpu, HardDrive, Info, MemoryStick } from "lucide-react"
import { Fact } from "@/components/visual/fact"
import { amount } from "@/components/visual/figures"
import { Gauge } from "@/components/visual/gauge"
import { SectionHeader } from "@/components/visual/section-header"
import { StatTile } from "@/components/visual/stat-tile"
import { Spinner } from "darkraise-ui/components/spinner"
import { errorMessage, readResource } from "@/api/client"
import { formatTime, formatUptime } from "@/lib/format"

import type { Summary } from "./types"

export type { Summary } from "./types"

function GaugeCard({ title, icon: Icon, children }: { title: string; icon: typeof Cpu; children: ReactNode }) {
  return (
    <Card role="region" aria-label={title}>
      <CardContent className="flex flex-col items-center gap-2 p-4">
        <span className="text-muted-foreground flex items-center gap-2 self-start text-sm font-medium">
          <Icon aria-hidden className="size-4" />
          {title}
        </span>
        {children}
      </CardContent>
    </Card>
  )
}

export function SummaryPage({ hostId }: { hostId: string }) {
  const summary = useQuery({
    queryKey: ["resource", hostId, "hostinfo.summary"],
    queryFn: () => readResource<Summary>(hostId, "hostinfo", "summary"),
  })
  const header = <SectionHeader icon={Info} title="Host information" />
  if (summary.isPending) return <Spinner aria-label="Loading host information" />
  if (summary.isError) {
    return (
      <div className="flex flex-col gap-4">
        {header}
        <Alert variant="destructive" role="alert">
          <AlertDescription>{errorMessage(summary.error)}</AlertDescription>
        </Alert>
      </div>
    )
  }
  const s = summary.data
  return (
    <div className="flex flex-col gap-4">
      {header}
      <div aria-label="Facts" role="group" className="flex flex-wrap gap-1">
        <Fact label="Hostname" value={s.hostname} mono />
        <Fact label="Operating system" value={s.os.prettyName} />
        <Fact label="Kernel" value={s.kernel} mono />
        <Fact label="Architecture" value={s.arch} mono />
        <Fact label="Darkpanel version" value={s.darkpanelVersion} mono />
        <Fact label="Booted" value={formatTime(s.bootTime)} />
      </div>
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4">
        <GaugeCard title="Memory" icon={MemoryStick}>
          <Gauge {...amount(s.memory.totalBytes - s.memory.availableBytes, s.memory.totalBytes)} label="Memory" titled />
        </GaugeCard>
        <GaugeCard title="Root filesystem" icon={HardDrive}>
          <Gauge {...amount(s.rootFs.totalBytes - s.rootFs.availableBytes, s.rootFs.totalBytes)} label="Disk" titled />
        </GaugeCard>
        <GaugeCard title="Swap" icon={Activity}>
          {s.swap.totalBytes === 0 ? (
            <p className="text-muted-foreground text-sm">No swap</p>
          ) : (
            <Gauge {...amount(s.swap.totalBytes - s.swap.freeBytes, s.swap.totalBytes)} label="Swap" titled />
          )}
        </GaugeCard>
        <div className="flex flex-col gap-4">
          <StatTile icon={Clock} figure={formatUptime(s.uptimeSeconds)} caption="Uptime" />
          <StatTile icon={Cpu} figure={s.load.one.toFixed(2)} caption={s.load.ofMachine === true ? "Load average of the whole machine" : "Load average"}>
            <div className="flex flex-wrap gap-x-3 text-sm tabular-nums">
              <span>{`5 min ${s.load.five.toFixed(2)}`}</span>
              <span>{`15 min ${s.load.fifteen.toFixed(2)}`}</span>
            </div>
            <span className="text-muted-foreground text-xs">{`${s.cpu.model} (${s.cpu.logicalCount} logical ${s.cpu.logicalCount === 1 ? "CPU" : "CPUs"})`}</span>
          </StatTile>
        </div>
      </div>
    </div>
  )
}
