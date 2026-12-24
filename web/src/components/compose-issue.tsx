import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import type { ComposeIssue } from "@/api/types"
import { CommandBlock } from "@/components/command-block"

// ComposeIssueNote stands where buttons are disabled that need Compose.
export function ComposeIssueNote({ issue }: { issue: ComposeIssue | undefined }) {
  if (issue === undefined) return null
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Alert variant="warning" role="status">
        <AlertTitle as="h3">Compose cannot run on this host</AlertTitle>
        <AlertDescription className="wrap-anywhere">{`${issue.reason}.`}</AlertDescription>
      </Alert>
      {issue.command !== undefined && <CommandBlock label="Run on the host" text={issue.command} />}
    </div>
  )
}
