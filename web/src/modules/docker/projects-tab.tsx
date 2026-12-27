import { useEffect, useRef, useState } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Boxes, CirclePlay, CircleStop, Download, RotateCw } from "lucide-react"
import { readResource } from "@/api/client"
import { ComposeIssueNote } from "@/components/compose-issue"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { Fact } from "@/components/visual/fact"
import type { Status } from "@/components/visual/status"
import { StatusPill } from "@/components/visual/status-pill"
import { formatTime } from "@/lib/format"
import { useHandOver } from "@/lib/return-focus"
import { Can } from "@/session/can"
import { DockerChange } from "./docker-change"
import { matches, OWNERS, projectOwner, projectStates, projectUpdate, updatable, type Filter, type ImageUpdates, type Offer, type ProjectUpdate } from "./image-updates"
import { NoneYet } from "./none-yet"
import { DOCKER_MODULE, dockerKey, dockerList, type DockerEngine, type DockerProject } from "./types"
import { AutomaticUpdates, ProjectUpdates, UpdatesFrame } from "./updates"
import type { ImageUpdatesView } from "./use-image-updates"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  loses?: string
}

const VERBS = [
  { verb: "Up", icon: CirclePlay, action: "docker.compose.up", title: (name: string) => `Start project ${name}` },
  { verb: "Down", icon: CircleStop, action: "docker.compose.down", title: (name: string) => `Take down project ${name}`, loses: "Take down" },
  { verb: "Pull", icon: Download, action: "docker.compose.pull", title: (name: string) => `Pull images of project ${name}` },
  { verb: "Restart", icon: RotateCw, action: "docker.compose.restart", title: (name: string) => `Restart project ${name}` },
]

function listOrNone(items: string[]): string {
  return items.length === 0 ? "none" : items.join(", ")
}

function runningStatus(p: DockerProject): Status {
  if (p.containers.length === 0 || p.running === 0) return "off"
  return p.running === p.containers.length && !p.unhealthy ? "ok" : "warn"
}

function runningText(p: DockerProject): string {
  const text = `${p.running} of ${p.containers.length} running`
  return p.unhealthy ? `${text}, ${p.unhealthy} unhealthy` : text
}

function parseProfiles(typed: string): string[] {
  return typed.split(/[,\s]+/).filter((p) => p !== "")
}

function sameList(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((entry, i) => entry === b[i])
}

interface ProjectCardProps {
  hostId: string
  project: DockerProject
  // Whether a link led to this project.
  shown: boolean
  updates: ImageUpdates | undefined
  updating: boolean
  noCompose: boolean
  onChange: (pending: Pending) => void
  onUpdate: (update: ProjectUpdate) => void
  onWindow: (update: ProjectUpdate) => void
  onSignIn: (offer: Offer) => void
}

function ProjectCard({ hostId, project, shown, updates, updating, noCompose, onChange, onUpdate, onWindow, onSignIn }: ProjectCardProps) {
  const name = useRef<HTMLSpanElement>(null)
  // A check can take the project out of the list that the filter leaves.
  const card = useRef<HTMLElement>(null)
  useHandOver(card)
  useEffect(() => {
    if (!shown) return
    card.current?.scrollIntoView({ block: "start" })
    card.current?.focus({ preventScroll: true })
  }, [shown])
  const [typed, setTyped] = useState(project.profiles.join(", "))
  const profiles = parseProfiles(typed)
  const edited = !sameList(profiles, project.profiles)
  const rows: [string, string][] = [
    ["Directory", project.directory],
    ["Compose files", listOrNone(project.files)],
    ["Env files", listOrNone(project.envFiles)],
    ["Containers", listOrNone(project.containers)],
  ]
  const { lastChange = "" } = project
  const profilesId = `project-${project.name}-profiles`
  const update = updates === undefined ? undefined : projectUpdate(updates, project.name)
  // The module a project belongs to is the only one that changes it.
  const { owner, target } = update ?? projectOwner(project)
  // An update recreates containers; a project without any is started instead.
  const offered = update !== undefined && update.updateAvailable && updatable(update) && (owner !== "docker" || project.containers.length > 0)

  return (
    <section ref={card} tabIndex={-1} aria-label={`Project ${project.name}`} className="scroll-mt-4 rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring">
      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-start justify-between gap-2">
            <CardTitle className="flex min-w-0 flex-wrap items-center gap-2">
              <span ref={name} className="wrap-anywhere">
                {project.name}
              </span>
              <StatusPill status={runningStatus(project)} label={runningText(project)} />
            </CardTitle>
            {offered && (
              <Can need="operate">
                <Button size="sm" disabled={noCompose} aria-label={`Update ${project.name}`} onClick={() => onUpdate(update)}>
                  Update
                </Button>
              </Can>
            )}
          </div>
          {owner !== "docker" && (
            <CardDescription>
              {`Compose project of ${OWNERS[owner].thing} `}
              <Link to={`/hosts/${hostId}/${owner}`} className="wrap-anywhere underline underline-offset-4">
                {target}
              </Link>
            </CardDescription>
          )}
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {project.hashChanged && (
            <Alert variant="warning" role="status">
              <AlertDescription>The project's files changed since the last Up in Darkpanel. Its plan says what differs.</AlertDescription>
            </Alert>
          )}
          {/* An agent of 1.0.0-rc.6 gives no reason. */}
          {(project.filesIssue !== undefined || project.configHash === "") && (
            <Alert variant="warning" role="status">
              <AlertDescription className="wrap-anywhere">
                {project.filesIssue === undefined ? "The project's files cannot be read." : `No Compose action can run: ${project.filesIssue}.`}
              </AlertDescription>
            </Alert>
          )}
          <div role="group" aria-label="Project details" className="flex flex-wrap items-center gap-1">
            {rows.map(([label, value]) => (
              <Fact key={label} label={label} value={value} mono />
            ))}
            {owner === "docker" && <Fact label="Last change by Darkpanel" value={project.lastRun === undefined ? "never" : formatTime(project.lastRun)} />}
            {owner === "docker" && lastChange !== "" && (
              <Link to={`/changes/${encodeURIComponent(lastChange)}`} className="ms-1 text-sm underline underline-offset-4">
                View change
              </Link>
            )}
          </div>
          {updates !== undefined && <ProjectUpdates updates={updates} name={project.name} updating={updating} of={name} onSignIn={onSignIn} />}
          {update !== undefined && <AutomaticUpdates hostId={hostId} update={update} onChange={() => onWindow(update)} />}
          {owner === "docker" && updatable({ owner, project: project.name }) && <Can need="admin">
          <div className="flex flex-col gap-2">
            <Label htmlFor={profilesId}>Profiles</Label>
            <Input id={profilesId} value={typed} placeholder="none" autoComplete="off" onChange={(e) => setTyped(e.target.value)} />
          </div>
          <div className="flex flex-wrap gap-2">
            {VERBS.map((v) => (
              <Button
                key={v.verb}
                variant="outline"
                disabled={noCompose}
                aria-label={`${v.verb} ${project.name}`}
                onClick={() =>
                  onChange({
                    action: v.action,
                    title: v.title(project.name),
                    loses: v.loses,
                    input: edited ? { project: project.name, profiles } : { project: project.name },
                  })
                }
              >
                <v.icon aria-hidden />
                {v.verb}
              </Button>
            ))}
          </div></Can>}
        </CardContent>
      </Card>
    </section>
  )
}

const NO_MATCH: Record<Filter, string> = { all: "No Compose projects", update_available: "No project has an update", unknown: "Every image could be checked" }

interface ProjectsTabProps {
  hostId: string
  // The project that the address names, if any.
  shown?: string | null
  updates: ImageUpdatesView
  isUpdating: (update: ProjectUpdate) => boolean
  onUpdate: (update: ProjectUpdate) => void
  onWindow: (update: ProjectUpdate) => void
  onSignIn: (offer: Offer) => void
}

// ProjectsTab lists the Compose projects found on the host with the state of
// their images, and updates, starts, takes down, pulls or restarts one through
// the change dialog.
export function ProjectsTab({ hostId, shown: named, updates, isUpdating, onUpdate, onWindow, onSignIn }: ProjectsTabProps) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [filter, setFilter] = useState<Filter>("all")
  const query = useQuery(dockerList<{ projects: DockerProject[] }>(hostId, "projects"))

  const engine = useQuery({
    queryKey: dockerKey(hostId, "engine"),
    queryFn: () => readResource<DockerEngine>(hostId, DOCKER_MODULE, "engine"),
  })
  const composeIssue = engine.data?.composeIssue

  let content
  if (query.data?.projects.length === 0) {
    content = <NoneYet hostId={hostId} title={NO_MATCH.all} />
  } else if (query.data !== undefined) {
    const { data } = updates
    const shown = data === undefined ? query.data.projects : query.data.projects.filter((p) => matches(filter, projectStates(data, p.name)))
    const updating = (name: string) => {
      const update = data === undefined ? undefined : projectUpdate(data, name)
      return update !== undefined && isUpdating(update)
    }
    content = (
      <UpdatesFrame updates={updates} filter={filter} onFilter={setFilter}>
        {shown.length === 0 ? (
          <Empty icon={Boxes} title={NO_MATCH[filter]} />
        ) : (
          <ul aria-label="Compose projects" className="flex flex-col gap-4">
            {shown.map((p) => (
              <li key={p.name}>
                <ProjectCard hostId={hostId} project={p} shown={p.name === named} updates={data} updating={updating(p.name)} noCompose={composeIssue !== undefined} onChange={setPending} onUpdate={onUpdate} onWindow={onWindow} onSignIn={onSignIn} />
              </li>
            ))}
          </ul>
        )}
      </UpdatesFrame>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <ReadState what="the projects" read={query} />
      <ComposeIssueNote issue={composeIssue} />
      {content}
      <DockerChange
        hostId={hostId}
        action={pending?.action ?? "docker.compose.up"}
        title={pending?.title ?? ""}
        input={pending?.input ?? null}
        loses={pending?.loses}
        onClose={() => setPending(null)}
      />
    </div>
  )
}
