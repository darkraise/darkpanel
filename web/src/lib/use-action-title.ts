import { useQuery } from "@tanstack/react-query"

// useActionTitle answers with what says in plain words what an action does, such as
// "Delete a backup destination". One it does not know is called by its name, as each is
// until the titles are loaded.
export function useActionTitle(): (action: string) => string {
  const titles = useQuery({
    queryKey: ["action-titles"],
    queryFn: () => import("./action-titles").then((m) => m.ACTION_TITLES),
    staleTime: Infinity,
    gcTime: Infinity,
  })
  return (action) => titles.data?.[action] ?? action
}
