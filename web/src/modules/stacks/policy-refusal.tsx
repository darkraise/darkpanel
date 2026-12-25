import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { SHEET_BODY, SHEET_CELL, SHEET_HEAD, SHEET_ROW, SHEET_TABLE, STACKED_FRAME } from "@/lib/table"
import { violation, type Violation } from "./stacks"

const COLUMNS: [label: string, field: keyof Violation][] = [
  ["File", "file"],
  ["Service", "service"],
  ["Key", "key"],
]

// PolicyRefusal lists what the policy for untrusted stacks refused of a plan
// (UX-7). The refusal names files, services and keys, never a value.
export function PolicyRefusal({ fields, change, admin }: { fields: { path: string; message: string }[]; change: "deploy" | "update"; admin: boolean }) {
  const refused = fields.map(violation)
  const builds = refused.filter((v) => v.service !== "—" && v.key === "build").length
  const trust = `${admin ? "" : "ask an admin to "}trust the stack to let its containers hold root.`
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <Alert variant="destructive" role="alert">
        <AlertTitle as="h3">{`The policy for untrusted stacks refused this ${change}`}</AlertTitle>
        <AlertDescription>
          {builds > 0 && "Darkpanel builds no images, not for a trusted stack either: publish the image to a registry and name it with image: in place of build:. "}
          {builds === 0 ? `Remove these keys, or ${trust}` : builds < refused.length && `Remove the other keys, or ${trust}`}
        </AlertDescription>
      </Alert>
      <div className={STACKED_FRAME}>
        <Table aria-label="Refused keys" className={SHEET_TABLE}>
          <TableHeader className={SHEET_HEAD}>
            <TableRow>
              {COLUMNS.map(([label]) => (
                <TableHead key={label}>{label}</TableHead>
              ))}
            </TableRow>
          </TableHeader>
          <TableBody className={SHEET_BODY}>
            {refused.map((v) => (
              <TableRow key={`${v.file} ${v.service} ${v.key}`} className={SHEET_ROW}>
                {COLUMNS.map(([label, field]) => (
                  <TableCell key={label} data-label={label} className={`h-auto py-1 whitespace-normal ${SHEET_CELL}`}>
                    <span className="min-w-0 font-mono text-xs wrap-anywhere @max-md:text-right">{v[field]}</span>
                  </TableCell>
                ))}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}
