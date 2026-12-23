import { useId } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { CheckField } from "@/components/form-dialog"

// Needs is what a dump holds that the users who own its data may not load, as
// the agent names it when it refuses the plan, and how often it did so.
export interface Needs {
  objects: string[]
  times: number
}

export interface SuperuserChoiceProps {
  instance: string
  needs: Needs | null
  // What PostgreSQL refused in the last restore of the snapshot.
  before?: string
  checked: boolean
  onChange: (on: boolean) => void
}

// counted is how many objects there are: a long list ends in "and 312 more".
function counted(objects: string[]): number {
  const more = /^and ([\d,]+) more$/.exec(objects[objects.length - 1] ?? "")
  return more === null ? objects.length : objects.length - 1 + Number(more[1]!.replace(/,/g, ""))
}

// SuperuserChoice says that a dump needs the superuser's rights, and offers them.
export function SuperuserChoice({ instance, needs, before, checked, onChange }: SuperuserChoiceProps) {
  const id = useId()
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {needs !== null ? (
        <>
          {/* A new element each time, since an alert that stays as it is is not read out again. */}
          <Alert key={needs.times} variant="destructive" role="alert">
            <AlertTitle as="h3">This dump needs superuser rights</AlertTitle>
            <AlertDescription>{`Nothing was changed. The database's own users may not load ${counted(needs.objects)} of its objects.`}</AlertDescription>
          </Alert>
          <section
            aria-label="Objects that need superuser rights"
            tabIndex={0}
            className="max-h-56 overflow-y-auto rounded-md border border-border p-3 font-mono text-xs leading-5 wrap-anywhere outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ul>
              {needs.objects.map((o, i) => (
                <li key={i}>{o}</li>
              ))}
            </ul>
          </section>
        </>
      ) : (
        <Alert variant="warning" role="note">
          <AlertTitle as="h3">The last restore needed superuser rights</AlertTitle>
          <AlertDescription className="wrap-anywhere">{before}</AlertDescription>
        </Alert>
      )}
      <CheckField
        id={id}
        label="Restore with superuser rights"
        note={
          <>
            <span className="block">{`Every statement of the dump then runs as the superuser of ${instance}.`}</span>
            <span className="block">Whoever made the dump or could change this database can take over the instance this way.</span>
            <span className="block">Tick this only if you trust all of them. No list shows code that somebody planted.</span>
            <span className="block">If you still have the database, drop these objects or give them to one of its users.</span>
            <span className="block">Then back it up again and restore that snapshot.</span>
          </>
        }
        checked={checked}
        onChange={onChange}
      />
    </div>
  )
}
