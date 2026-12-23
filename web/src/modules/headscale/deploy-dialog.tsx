import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Link } from "react-router"
import { readAction } from "@/api/client"
import type { Host } from "@/api/types"
import { CheckField, FormDialog, Picker, TextField } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { useFormPlan } from "@/lib/form-plan"
import { NPM_ACTION_VERSION, npmFleetKey, type InstancesOutput } from "@/modules/npm/types"
import { asSentences, atFields, baseProblem, DEFAULT_BASE, domainProblem, hostPath, useCloudflare, useHosts, useStatus, whyNotDeploy, type ServerReview } from "./headscale"
import type { KeptData, Server } from "./types"

const DEPLOY = "headscale.server.deploy"
type Proxy = "npm" | "own"

// useNotPublic is why a host cannot publish a server through Nginx Proxy Manager, or nothing.
function useNotPublic(host: Host | undefined): string | undefined {
  const list = useQuery({ queryKey: npmFleetKey, queryFn: () => readAction<InstancesOutput>("npm.instance.list", NPM_ACTION_VERSION, {}) })
  const status = list.data?.instances.find((i) => i.hostId === host?.id)?.status
  if (host === undefined || status === undefined) return undefined
  if (!status.deployed) return `Nginx Proxy Manager is not deployed on ${host.name}.`
  return status.public === "confirmed" ? undefined : `Nobody has confirmed that ${host.name} can be reached from the internet.`
}

// misfit is why a server of this name cannot go on with kept data, or nothing.
function misfit({ domain, usable, reason }: KeptData, wanted: string): string | undefined {
  if (!usable) return asSentences(reason)
  return wanted === "" || wanted === domain ? undefined : `It belongs to the server ${domain}.`
}

function PageLink({ to, text }: { to: string; text: string }) {
  return (
    <Link to={to} className="self-start text-sm wrap-anywhere underline underline-offset-4">
      {text}
    </Link>
  )
}

export interface DeployDialogProps {
  // undefined until they are read.
  servers: Server[] | undefined
  // The host whose kept data it was opened for.
  from?: Server
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

// DeployDialog asks where a new server runs and what it is called.
export function DeployDialog({ servers, from, hidden, onCancel, onReview }: DeployDialogProps) {
  const hosts = useHosts()
  const cloudflare = useCloudflare()
  const [chosen, setChosen] = useState(from?.hostId ?? "")
  const [domain, setDomain] = useState(from?.keptDomain ?? "")
  const [proxy, setProxy] = useState<Proxy>("npm")
  const [ownBase, setOwnBase] = useState(false)
  const [base, setBase] = useState(DEFAULT_BASE)
  const [useKept, setUseKept] = useState(from !== undefined)
  const [submitted, setSubmitted] = useState(false)

  const all = (hosts.data?.hosts ?? []).filter((h) => h.state === "enrolled").map((h) => ({ host: h, reason: whyNotDeploy(h, servers?.find((s) => s.hostId === h.id)) }))
  const free = all.filter((h) => h.reason === undefined).map((h) => h.host)
  // The controller's host is proposed: whoever controls it has the fleet anyway. From then on
  // nothing but a choice changes the host.
  const proposed = free.find((h) => h.isLocal) ?? free[0]
  if (chosen === "" && servers !== undefined && proposed !== undefined) setChosen(proposed.id)
  const { host, reason } = all.find((h) => h.host.id === chosen) ?? {}
  const lost = chosen === "" || hosts.data === undefined ? undefined : host === undefined ? "This host is gone. Choose another one." : reason && `${host.name}: ${reason}`
  const status = useStatus(chosen, host !== undefined && reason === undefined)
  const kept = status.data?.keptData ?? null
  const unfit = kept === null ? undefined : misfit(kept, domain)
  const using = kept !== null && useKept && unfit === undefined
  const notPublic = useNotPublic(host)

  const plan = useFormPlan({
    action: DEPLOY,
    fields: ["hostId", "domain", "proxy", ...(kept === null ? [] : ["useExisting"]), ...(ownBase && !using ? ["baseDomain"] : [])],
    explain: atFields({ "headscale.already_deployed": "hostId", "headscale.name_taken": "domain", "headscale.name_proxied": "domain", "npm.not_public": "proxy", "headscale.data_exists": "useExisting" }),
    onPlanned: (made, input) =>
      onReview({
        hostId: host!.id, action: DEPLOY, title: `Deploy ${domain} on ${host!.name}`, input, plan: made, done: `Headscale runs at https://${domain}`, unchanged: "Nothing was left behind.",
        doing: proxy === "npm" ? "Starting Headscale, then requesting the certificate." : "Starting Headscale.",
      }),
  })
  // The ending that kept data has already stays, so it is not asked for then.
  const ending = ownBase && !using ? base : DEFAULT_BASE
  const problems = {
    host: host === undefined && lost === undefined ? "Choose a host." : lost,
    domain: domainProblem(domain, ending),
    proxy: proxy === "npm" ? notPublic : undefined,
    base: ownBase && !using ? baseProblem(base) : undefined,
  }

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  return (
    <FormDialog
      title="Deploy a Headscale server"
      description="It runs in a container on one of your hosts, and devices sign in at its name."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = host !== undefined && Object.values(problems).every((p) => p === undefined)
        plan.submit(form, sound ? { hostId: host.id, domain, proxy, ...(using && { useExisting: true }), ...(ownBase && !using && { baseDomain: base }) } : null)
      }}
    >
      <ReadState what="the hosts" read={hosts} />
      <div className="flex min-w-0 flex-col gap-2">
        <Picker
          id="hs-host"
          label="Host"
          value={chosen}
          options={all.map(({ host: h, reason: why }): [string, string, string?] => [h.id, h.name, why])}
          error={(submitted ? problems.host : lost) ?? plan.refused.hostId}
          onChange={changing(setChosen)}
        />
        <p className="text-xs text-muted-foreground">Whoever controls this host controls the network of every host that joins.</p>
      </div>
      <div className="flex min-w-0 flex-col gap-2">
        <TextField
          id="hs-domain"
          label="Server name"
          value={domain}
          error={(submitted ? problems.domain : undefined) ?? plan.refused.domain}
          note="A name whose DNS record points at this host. It cannot be changed later."
          onChange={changing((name: string) => setDomain(name.trim().toLowerCase()))}
        />
        {cloudflare && <PageLink to="/cloudflare/dns" text="DNS records" />}
      </div>
      {kept !== null && (
        <CheckField
          id="hs-kept"
          label={`Use the data of ${kept.domain === "" ? "an earlier server" : kept.domain}`}
          note={unfit ?? "Its devices come back without signing in again."}
          error={plan.refused.useExisting}
          checked={using}
          disabled={unfit !== undefined}
          onChange={changing((on: boolean) => {
            setUseKept(on)
            if (on) setDomain(kept.domain)
          })}
        />
      )}
      <div className="flex min-w-0 flex-col gap-2">
        <Picker
          id="hs-proxy"
          label="Publish through"
          value={proxy}
          options={[
            ["npm", "Nginx Proxy Manager on this host"],
            ["own", "My own proxy on this host"],
          ]}
          error={problems.proxy ?? plan.refused.proxy}
          onChange={changing((to: string) => setProxy(to as Proxy))}
        />
        {host !== undefined && (problems.proxy ?? plan.refused.proxy) !== undefined && <PageLink to={hostPath(host.id, "/npm")} text={`Nginx Proxy Manager of ${host.name}`} />}
      </div>
      {!using && (
        <CheckField id="hs-own-base" label="Change the ending of device names" note={`Otherwise they end in ${DEFAULT_BASE}.`} checked={ownBase} onChange={changing(setOwnBase)}>
          {ownBase && (
            <TextField id="hs-base" label="Device names end in" value={base} error={(submitted ? problems.base : undefined) ?? plan.refused.baseDomain} note="It cannot be changed later." onChange={changing((name: string) => setBase(name.trim().toLowerCase()))} />
          )}
        </CheckField>
      )}
    </FormDialog>
  )
}
