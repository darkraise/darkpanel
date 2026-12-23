import { useEffect, useState } from "react"
import { CommandBlock } from "@/components/command-block"
import { FormDialog, Picker, TextField } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { useFormPlan } from "@/lib/form-plan"
import { guideAt, useUsers, type ServerReview } from "./headscale"
import { loginCommand, userNameProblem } from "./manage"
import { NoCommand } from "./no-command"
import type { Server } from "./types"

const REGISTER = "headscale.node.register"
const FIRST = "hs-device-code"
// No user can be called this.
const NEW = "+"

export interface AddDeviceProps {
  server: Server
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

// AddDevice lets a laptop or a phone in that waits at the server, by the code it shows.
export function AddDevice({ server, hidden, onCancel, onReview }: AddDeviceProps) {
  const { hostId, domain } = server
  const users = useUsers(hostId)
  const [code, setCode] = useState("")
  const [chosen, setChosen] = useState("")
  const [name, setName] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const names = (users.data?.users ?? []).map((u) => u.name)
  // One is proposed only where there is no other.
  const [only = NEW, ...others] = names
  const owner = chosen !== "" ? chosen : users.data === undefined || others.length > 0 ? "" : only
  const createUser = owner === NEW
  const command = loginCommand(server)

  const plan = useFormPlan({
    action: REGISTER,
    hostId,
    fields: ["code", "user"],
    onPlanned: (made, input) => onReview({ hostId, agent: true, action: REGISTER, title: `Let a device in to ${domain}`, input, plan: made, done: "The device is in the network", unchanged: "No device was added.", doubtful: "Look at Devices: it may have been let in all the same." }),
  })
  const problems = {
    code: code.trim() === "" ? "Enter the link or the code that the device shows." : undefined,
    user: owner === "" ? "Choose a user." : undefined,
    name: createUser ? userNameProblem(name) : undefined,
  }

  // The dialog, once it is there, puts the focus on its first button, which copies the command.
  useEffect(() => {
    const id = window.setTimeout(() => document.getElementById(FIRST)?.focus())
    return () => window.clearTimeout(id)
  }, [])

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  return (
    <FormDialog
      title="Add a laptop or phone"
      description={`It joins the network of ${domain} and belongs to a person.`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = Object.values(problems).every((p) => p === undefined)
        plan.submit(form, sound ? { code: code.trim(), user: createUser ? name : owner, ...(createUser && { createUser }) } : null)
      }}
    >
      <ol className="flex min-w-0 list-decimal flex-col gap-4 ps-5 marker:text-sm">
        <li>
          {command === undefined ? <NoCommand host={server.host} what="address" /> : <CommandBlock label="Sign the device in at this address" text={command} />}
          <p className="mt-2 text-xs text-muted-foreground">Your other network stays. Go back with tailscale switch.</p>
          <a href={guideAt("add-a-laptop-or-phone")} target="_blank" rel="noreferrer" className="text-sm underline underline-offset-4">
            How to do it on a phone
          </a>
        </li>
        <li>
          <TextField
            id={FIRST}
            label="Paste the link or the code it shows"
            value={code}
            error={(submitted ? problems.code : undefined) ?? plan.refused.code}
            note="Only add a device you have in front of you."
            onChange={changing(setCode)}
          />
        </li>
        <li>
          <ReadState what="the users" read={users} />
          {users.data !== undefined && (
            <div className="flex min-w-0 flex-col gap-3">
              <Picker
                id="hs-device-user"
                label="Whose device is it?"
                value={owner}
                options={[...names.map((n): [string, string] => [n, n]), [NEW, "New user"]]}
                error={(submitted ? problems.user : undefined) ?? (createUser ? undefined : plan.refused.user)}
                onChange={changing(setChosen)}
              />
              {createUser && (
                <TextField
                  id="hs-device-new-user"
                  label="Name of the new user"
                  value={name}
                  error={(submitted ? problems.name : undefined) ?? plan.refused.user}
                  onChange={changing((typed: string) => setName(typed.trim().toLowerCase()))}
                />
              )}
            </div>
          )}
        </li>
      </ol>
    </FormDialog>
  )
}
