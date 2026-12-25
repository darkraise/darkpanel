import type { ReactNode } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { CircleHelp, History } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import { CommandBlock } from "@/components/command-block"
import { Section } from "@/components/section"
import { formatAgo, formatDay } from "@/lib/format"
import { useCanOnHost } from "@/session/can"
import { acceptedText, endedText, isAccepted, objectOf, pageName, useCanCheck, type Item } from "./baseline"
import type { Finding, Remedy, Report } from "./types"

function Words({ children }: { children: ReactNode }) {
  return <p className="text-sm wrap-anywhere">{children}</p>
}

// ReadValues are the values a check looked at, one a line, under the object they
// belong to.
function ReadValues({ object = "", read }: { object?: string; read: string }) {
  const values = [objectOf(object), ...read.split("; ")].filter((v) => v !== "")
  return (
    <ul className="flex flex-col gap-1 font-mono text-xs">
      {values.map((value, i) => (
        <li key={i} className="wrap-anywhere">
          {value}
        </li>
      ))}
    </ul>
  )
}

// Marked shows the names of a page's controls, which stand between two asterisks
// each, as the page shows them.
function Marked({ text }: { text: string }) {
  return text.split("**").map((part, i) => (i % 2 === 0 ? part : <strong key={i}>{part}</strong>))
}

type Of = Pick<Report, "hostId" | "state" | "checkedAt">

function WhatToDo({ remedy: { text, page, scope, commands }, of, now }: { remedy: Remedy; of: Of; now?: number }) {
  const allowed = useCanOnHost(scope)
  const mayCheck = useCanCheck(of.state)
  // The host's page has read the list. No member is an operator of the controller's own host.
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts, enabled: false })
  const own = hosts.data?.hosts.find((h) => h.id === of.hostId)?.isLocal === true
  return (
    <Section title="What to do">
      <Words>
        {!allowed && `An ${scope === "admin" || own ? "admin" : "operator"} can do this: `}
        <Marked text={text} />
      </Words>
      {allowed && page !== "" && (
        <div>
          <Button size="sm" asChild>
            <Link to={`/hosts/${encodeURIComponent(of.hostId)}/${page}`}>{`Open ${pageName(page)}`}</Link>
          </Button>
        </div>
      )}
      {commands.map((c) => (
        <CommandBlock key={c.text} label={c.label} text={c.text} />
      ))}
      <p className="text-xs text-muted-foreground">
        {`Checked ${formatAgo(of.checkedAt, now).toLowerCase()}.`}
        {mayCheck && " Press Check now after a repair."}
      </p>
    </Section>
  )
}

export interface FindingViewProps {
  item: Item
  of: Of
  now?: number
}

// FindingView is what stands in the sheet of a finding, or of a check without one.
export function FindingView({ item: { check, finding }, of, now }: FindingViewProps) {
  const admin = useCanOnHost("admin")
  const ground = (
    <>
      <Section title="What is expected">
        <Words>{finding?.expected ?? check.expected}</Words>
      </Section>
      <Section title="Why it matters">
        <Words>{check.why}</Words>
      </Section>
    </>
  )
  if (finding === undefined) {
    const passed = check.outcome === "passed"
    return (
      <>
        <Section title={passed ? "What was read" : check.outcome === "not_applicable" ? "Why it does not apply" : "Why it is unknown"}>
          {passed ? <ReadValues read={check.read} /> : <Words>{check.reason}</Words>}
        </Section>
        {ground}
      </>
    )
  }
  const ended = endedText(finding)
  return (
    <>
      {finding.unconfirmed && (
        <Alert variant="warning">
          <CircleHelp aria-hidden />
          <AlertDescription className="wrap-anywhere">{`The last check could not look again: ${check.reason} Last seen ${formatDay(finding.seenAt)}.`}</AlertDescription>
        </Alert>
      )}
      {ended !== null && (
        <Alert>
          <History aria-hidden />
          <AlertDescription className="wrap-anywhere">{ended}</AlertDescription>
        </Alert>
      )}
      <Section title="What was read">
        <ReadValues object={finding.object} read={finding.read} />
        {!admin && finding.object.startsWith("unit:") && <Words>An admin can see which file.</Words>}
        {!finding.unconfirmed && check.reason !== "" && <Words>{`There may be more: ${check.reason}`}</Words>}
      </Section>
      {ground}
      <WhatToDo remedy={finding.remedy} of={of} now={now} />
      {isAccepted(finding) && (
        <Section title="Accepted">
          <Words>{acceptedText(finding.acceptance!)}</Words>
          <Words>{finding.acceptance!.reason}</Words>
        </Section>
      )}
    </>
  )
}

// Decisions are what an admin can do about a finding, at the foot of its sheet.
export function Decisions({ finding, onAccept, onWithdraw }: { finding: Finding; onAccept: () => void; onWithdraw: () => void }) {
  if (!isAccepted(finding)) {
    return (
      <Button variant="outline" onClick={onAccept}>
        Accept…
      </Button>
    )
  }
  return (
    <>
      <Button variant="outline" onClick={onWithdraw}>
        Withdraw
      </Button>
      <Button variant="outline" onClick={onAccept}>
        Change…
      </Button>
    </>
  )
}
