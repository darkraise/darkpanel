import { Alert, AlertDescription } from "darkraise-ui/components/alert"

// Missing says what a form that stands in a page still needs, once somebody has pressed its
// button. In a dialog FormDialog says it.
export function Missing({ children }: { children: string | undefined }) {
  return (
    children !== undefined && (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{children}</AlertDescription>
      </Alert>
    )
  )
}
