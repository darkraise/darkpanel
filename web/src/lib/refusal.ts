// inWordsFor gives err, which something done to a change of action met, the words that
// this action has for it, if there are any, and answers it. The page of a change is among
// what a browser loads at start, so the words load once they are needed.
export async function inWordsFor(action: string, err: unknown): Promise<unknown> {
  if (action.startsWith("cloudflare.record.")) (await import("./dns-refusal").catch(() => null))?.inWords(err)
  return err
}
