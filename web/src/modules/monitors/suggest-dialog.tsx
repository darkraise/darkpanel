import { useState } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Activity, LoaderCircle } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import type { Host } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { FormDialog } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { statusIcon, statusText } from "@/components/visual/status"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { refusedFields, useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, WRAPPED } from "@/lib/table"
import { named, told } from "./ask"
import { answerText, sentence } from "./monitors"
import { PlacePicker } from "./place-picker"
import { firstPlace, hostNamed, listed } from "./places"
import type { MonitorList, Suggestion, SuggestionList, Tested, TestResult } from "./types"

const ADD = "monitors.suggestion.add"

// The most monitors that one change adds, that one host checks, and that there are.
const AT_ONCE = 100
const AT_PLACE = 200
const IN_FLEET = 500

const TEST_TIMEOUT = 10 // seconds, as the monitors get it
const TESTED = ["placeId", "checks"]

const TEXTS = { title: "Suggest monitors", description: "Names Darkpanel knows. Nothing is added until you choose." }

interface FrameProps {
  // What is monitored already, for the room that is left.
  list?: MonitorList
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

function Asking() {
  return (
    <p role="status" className="flex items-center gap-2 py-6 text-sm">
      <LoaderCircle aria-hidden className="size-4 animate-spin" />
      Asking your hosts…
    </p>
  )
}

function Notes({ known: { monitored, turnedOff, unreadable, unlisted } }: { known: SuggestionList }) {
  const notes = [
    monitored > 0 && `${monitored} ${monitored === 1 ? "name is" : "names are"} monitored already.`,
    turnedOff > 0 && `${turnedOff} proxy ${turnedOff === 1 ? "host is" : "hosts are"} turned off.`,
    unreadable.length > 0 && `${listed(unreadable)} did not answer, so ${unreadable.length === 1 ? "its" : "their"} names are missing.`,
    unlisted.length > 0 && `${listed(unlisted)} ${unlisted.length === 1 ? "knows" : "know"} more names than fit here. They follow once some of these are monitored.`,
  ].filter((note) => note !== false)
  if (notes.length === 0) return null
  return (
    <ul aria-label="Left out" className="flex flex-col gap-1 text-sm text-muted-foreground">
      {notes.map((note) => (
        <li key={note} className="wrap-anywhere">
          {note}
        </li>
      ))}
    </ul>
  )
}

// SuggestDialog offers the names that Darkpanel knows from elsewhere as monitors.
export function SuggestDialog({ onAdd, ...frame }: FrameProps & { onAdd: () => void }) {
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  // Each read asks the hosts, so only opening the dialog reads. The key stands apart
  // from the monitors', which every change reads again.
  const known = useQuery({ queryKey: ["monitor-suggestions"], queryFn: () => readAction<SuggestionList>("monitors.suggestion.list", 1), staleTime: Infinity, gcTime: 0 })
  const none = known.data?.suggestions.length === 0
  if (hosts.data !== undefined && known.data !== undefined && !none) return <Suggestions {...frame} known={known.data} hosts={hosts.data.hosts} />
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : frame.onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{TEXTS.title}</DialogTitle>
          <DialogDescription>{TEXTS.description}</DialogDescription>
        </DialogHeader>
        {none && known.data !== undefined ? (
          <>
            <EmptyState
              icon={<Activity aria-hidden />}
              title="Nothing new to suggest"
              description="Darkpanel looked at proxy hosts, tunnels, DERP and Headscale servers and the panel's name."
              action={<Button onClick={onAdd}>Add monitor</Button>}
            />
            <Notes known={known.data} />
          </>
        ) : (
          <>
            <ReadState what="the suggestions" read={known} loading={<Asking />} />
            <ReadState what="the hosts" read={hosts} loading={known.isPending ? null : undefined} />
          </>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={frame.onCancel}>
            Cancel
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// roomFor is how many monitors can be added at once with this host, and in words
// what holds more of them up.
function roomFor(placeId: string, place: string, list: MonitorList | undefined): { most: number; why: string } {
  const here = AT_PLACE - (list?.places.find((p) => p.id === placeId)?.monitors ?? 0)
  const all = IN_FLEET - (list?.monitors.length ?? 0)
  const most = Math.max(0, Math.min(AT_ONCE, here, all))
  if (most === AT_ONCE) return { most, why: `${AT_ONCE} at a time` }
  return { most, why: `${here <= all ? place : "The fleet"} has room for ${most === 0 ? "no" : most} more` }
}

function Result({ tested, testing }: { tested: Tested | undefined; testing: boolean }) {
  if (testing) return <span className="text-muted-foreground">Testing…</span>
  if (tested === undefined) return "—"
  const status = tested.passed ? "ok" : "error"
  const Icon = statusIcon[status]
  return (
    <span className={`flex max-w-[19cqi] items-start gap-1.5 ${WRAPPED}`}>
      <Icon aria-hidden className={`size-3.5 shrink-0 translate-y-0.5 ${statusText[status]}`} />
      {tested.passed ? answerText(tested) : sentence(tested.detail)}
    </span>
  )
}

interface RowProps {
  id: string
  suggestion: Suggestion
  ticked: boolean
  // Whether no more can be ticked.
  full: boolean
  testing: boolean
  tested: Tested | undefined
  error?: string
  onTick: (on: boolean) => void
}

function Row({ id, suggestion: s, ticked, full, testing, tested, error, onTick }: RowProps) {
  return (
    <TableRow className={STACKED_ROW}>
      <TableCell className="@max-3xl:h-auto @max-3xl:p-0">
        <div className="flex items-start gap-2">
          <Checkbox
            id={id}
            className="mt-0.5"
            checked={ticked}
            disabled={full && !ticked}
            aria-invalid={error !== undefined}
            aria-describedby={error !== undefined ? `${id}-note` : undefined}
            onCheckedChange={(on) => onTick(on === true)}
          />
          <div className={`max-w-[18cqi] ${WRAPPED}`}>
            <Label htmlFor={id}>{s.name}</Label>
            {error !== undefined && (
              <p id={`${id}-note`} className="text-sm text-destructive-text">
                {error}
              </p>
            )}
          </div>
        </div>
      </TableCell>
      <TableCell data-label="Address" className={STACKED_CELL}>
        <div className={`flex max-w-[20cqi] flex-col gap-1 @max-3xl:items-end ${WRAPPED}`}>
          <span className="font-mono text-xs">{s.target}</span>
          {s.expectStatus !== "" && <span className="text-xs text-muted-foreground">Behind an access list: this tells whether the proxy answers, not whether the site does.</span>}
        </div>
      </TableCell>
      <TableCell data-label="Found in" className={STACKED_CELL}>
        <div className={`max-w-[16cqi] ${WRAPPED}`}>{s.sources.join(", ")}</div>
      </TableCell>
      <TableCell data-label="Belongs to" className={STACKED_CELL}>
        <div className={`max-w-[14cqi] ${WRAPPED}`}>{s.hostName || "—"}</div>
      </TableCell>
      <TableCell data-label="Result" className={STACKED_CELL}>
        <Result tested={tested} testing={testing} />
      </TableCell>
    </TableRow>
  )
}

function Suggestions({ known, hosts, list, hidden, onCancel, onReview }: FrameProps & { known: SuggestionList; hosts: Host[] }) {
  const { suggestions } = known
  const [placeId, setPlaceId] = useState(() => firstPlace(hosts))
  const [ticked, setTicked] = useState<string[]>([])
  const [results, setResults] = useState<Record<string, Tested>>({})
  // Whether a button was pressed that needs a choice.
  const [pressed, setPressed] = useState(false)
  const place = hostNamed(hosts, placeId)
  const { most, why } = roomFor(placeId, place, list)
  const chosen = suggestions.filter((s) => ticked.includes(s.name))

  const plan = useFormPlan({
    action: ADD,
    fields: ["placeId", "monitors"],
    onPlanned: (made, input) => onReview({ action: ADD, title: `Add ${named(chosen)}`, input, plan: made, done: told(chosen, "added") }),
  })
  const test = useMutation({
    mutationFn: (these: Suggestion[]) =>
      readAction<TestResult>("monitors.monitor.test", 1, {
        placeId,
        checks: these.map(({ name, target, expectStatus, acceptUntrusted }) => ({
          id: name, kind: "http", target, timeoutSeconds: TEST_TIMEOUT, ...(expectStatus !== "" && { expectStatus }), ...(acceptUntrusted && { acceptUntrusted }),
        })),
      }),
  })
  const asked = test.variables ?? []
  const untested = test.error === null ? {} : refusedFields(test.error, TESTED)
  let said = ""
  if (test.isPending) said = `Testing ${asked.length === 1 ? "1 name" : `${asked.length} names`} from ${place}…`
  else if (test.data !== undefined && test.data.problem !== "") said = `The test could not run: ${test.data.problem}.`
  else if (test.data !== undefined) said = `${test.data.results.filter((r) => r.passed).length} of ${test.data.results.length} passed.`
  else if (untested[""] !== undefined) said = `The test could not run: ${untested[""]}`

  const at = (these: Suggestion[], { name }: Suggestion) => these.findIndex((s) => s.name === name)
  const error = (s: Suggestion) => plan.refused[`monitors/${at(chosen, s)}`] ?? untested[`checks/${at(asked, s)}`]
  // One of the names that was refused shows it at its row.
  const refused = plan.refused[""] ?? (chosen.some((s) => error(s) !== undefined) ? undefined : plan.refused.monitors)

  function tick(names: string[]) {
    setTicked(names)
    setPressed(false)
    plan.forget()
  }
  function choosePlace(id: string) {
    setPlaceId(id)
    setResults({})
    test.reset()
    plan.forget()
  }
  // ready reports whether there is something to test or to add, and says what is
  // missing otherwise.
  function ready(form: HTMLFormElement): boolean {
    setPressed(true)
    if (placeId === "") focusFirstInvalid(form)
    return placeId !== "" && chosen.length > 0
  }
  function runTest(form: HTMLFormElement) {
    if (!ready(form)) return
    test.mutate(chosen, {
      onSuccess: (answer) => setResults((old) => ({ ...old, ...Object.fromEntries(answer.results.map((r) => [r.id, r])) })),
      onError: (err) => {
        if (refusedFields(err, TESTED)[""] === undefined) focusFirstInvalid(form)
      },
    })
  }

  return (
    <FormDialog
      {...TEXTS}
      wide
      hidden={hidden}
      busy={plan.busy}
      refused={pressed && chosen.length === 0 ? "Tick the names you want first." : refused}
      submit={chosen.length === 0 ? "Add monitors" : `Add ${chosen.length === 1 ? "1 monitor" : `${chosen.length} monitors`}`}
      other={
        <>
          <p role="status" className="min-h-5 min-w-0 flex-1 self-center text-sm wrap-anywhere max-sm:self-stretch">
            {said}
          </p>
          <BusyButton type="button" variant="outline" busy={test.isPending} onClick={(e) => runTest(e.currentTarget.form!)}>
            Test selected
          </BusyButton>
          <Button type="button" variant="outline" onClick={onCancel}>
            Cancel
          </Button>
        </>
      }
      onCancel={onCancel}
      onSubmit={(form) => {
        if (!ready(form)) return
        const monitors = chosen.map(({ name, target, hostId, expectStatus, acceptUntrusted }) => ({
          name, target, ...(hostId !== "" && { hostId }), ...(expectStatus !== "" && { expectStatus }), ...(acceptUntrusted && { acceptUntrusted }),
        }))
        plan.submit(form, { placeId, monitors })
      }}
    >
      <PlacePicker id="suggest-placeId" hosts={hosts} value={placeId} error={plan.refused.placeId ?? untested.placeId} onChange={choosePlace} />
      <div className="flex flex-wrap items-center gap-3">
        <Button
          type="button"
          size="sm"
          variant="outline"
          onClick={() => tick([...ticked, ...suggestions.map((s) => s.name).filter((name) => !ticked.includes(name))].slice(0, most))}
        >
          Select all
        </Button>
        {suggestions.length > most && <p className="min-w-0 text-sm wrap-anywhere text-muted-foreground">{why}</p>}
      </div>
      <div className={STACKED_FRAME}>
        <Table aria-label="Suggestions" className={`${STACKED_TABLE} @3xl:[&_td]:px-2 @3xl:[&_th]:px-2`}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>Address</TableHead>
              <TableHead>Found in</TableHead>
              <TableHead>Belongs to</TableHead>
              <TableHead>Result</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {suggestions.map((s, i) => (
              <Row
                key={s.name}
                id={`suggest-${i}`}
                suggestion={s}
                ticked={ticked.includes(s.name)}
                full={ticked.length >= most}
                testing={test.isPending && at(asked, s) !== -1}
                tested={results[s.name]}
                error={error(s)}
                onTick={(on) => tick(on ? [...ticked, s.name] : ticked.filter((name) => name !== s.name))}
              />
            ))}
          </TableBody>
        </Table>
      </div>
      <Notes known={known} />
    </FormDialog>
  )
}
