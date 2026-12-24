import type { ChangeError } from "@/api/types"

// The page of a change is among what a browser loads at start, so the words of an
// action load once they are needed.
export const hasWords = (action: string) => action.startsWith("cloudflare.record.")
const wordsOf = async (action: string) => (hasWords(action) ? import("./dns-refusal").catch(() => null) : null)

// inWordsFor gives err, which something done to a change of action met, the words that
// this action has for it, if there are any, and answers it.
export async function inWordsFor(action: string, err: unknown): Promise<unknown> {
  const words = await wordsOf(action)
  words?.inWords(err)
  return err
}

// ownWordsFor is what the page of a change of action says of the error it ended with, in
// the words that the action's dialogs have for it; the error's own message without any.
export async function ownWordsFor(action: string, error: ChangeError): Promise<string> {
  const words = await wordsOf(action)
  return words?.ownText(error) ?? error.message
}
