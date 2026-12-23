import { serverLines } from "./dns"

// ServedBy says beside a plan which hosts serve the name of the record.
export function ServedBy({ name, serving, unasked }: { name: string; serving: string[]; unasked: string[] }) {
  return (
    <ul className="flex flex-col gap-1">
      {serverLines(name, serving, unasked).map((line) => (
        <li key={line} className="wrap-anywhere">
          {line}
        </li>
      ))}
    </ul>
  )
}
