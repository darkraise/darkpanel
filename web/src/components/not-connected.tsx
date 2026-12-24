import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"

// NotConnected stands in place of what needs an account of a provider while there
// is none. to is the page that connects one.
export function NotConnected({ account, to }: { account: string; to: string }) {
  return (
    <Alert role="status">
      <AlertDescription>
        {`No ${account} account is connected. `}
        <Link to={to} className="underline underline-offset-4">
          Connect an account
        </Link>
        {" first."}
      </AlertDescription>
    </Alert>
  )
}
