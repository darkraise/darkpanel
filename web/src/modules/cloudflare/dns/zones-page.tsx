import { useQuery } from "@tanstack/react-query"
import { Loading, ReadState } from "@/components/section"
import { isNotConnected, zonesRead } from "./reads"
import { NotConnected, ZonesHeader, ZonesView } from "./zones-view"

// ZonesPage lists the domains of the connected account.
export function ZonesPage() {
  const list = useQuery(zonesRead)
  if (isNotConnected(list.error)) {
    return (
      <>
        <ZonesHeader />
        <NotConnected />
      </>
    )
  }
  return (
    <>
      <ZonesHeader read={list.data && { at: list.data.readAt, busy: list.isFetching, onRefresh: () => void list.refetch() }} />
      <ReadState what="the domains" read={list} loading={<Loading label="Loading domains" />} />
      {list.data !== undefined && <ZonesView zones={list.data.zones} />}
    </>
  )
}
