import { useState } from "react"

// Read is what a page needs of a query to say how it stands.
export interface Read {
  error: Error | null
  errorUpdatedAt: number
  isPending: boolean
  isFetching: boolean
  // A list read by pages has an error of its own for a next page that failed,
  // which is neither of these.
  isLoadingError: boolean
  isRefetchError: boolean
  refetch: () => Promise<{ isError: boolean }>
}

// useFailure is the error of a read's last answer, or null. A query that never
// had data forgets its error as soon as it is read again and counts as pending,
// so the error is kept here until the next answer: what shows it, and the focus
// on its Retry, stay while Retry or a poll runs.
export function useFailure(read: Read): Error | null {
  const failure = read.isLoadingError || read.isRefetchError ? read.error : null
  const at = read.errorUpdatedAt
  const [last, setLast] = useState({ failure, at })
  if (failure !== null && (failure !== last.failure || at !== last.at)) setLast({ failure, at })
  if (failure !== null || !read.isPending) return failure
  // The time tells another query's failure apart, such as that of another folder.
  return at === last.at ? last.failure : null
}
