import { ApiError, readAction } from "@/api/client"
import { inWords } from "@/lib/dns-refusal"
import { CLOUDFLARE_ACTION_VERSION } from "../types"
import type { RecordList, ZoneDetails, ZoneExport, ZoneList } from "./types"

async function read<O>(action: string, input: object = {}): Promise<O> {
  try {
    return await readAction<O>(action, CLOUDFLARE_ACTION_VERSION, input)
  } catch (err) {
    throw inWords(err)
  }
}

// Cloudflare counts every request, so a read that failed is not repeated by itself.
const retry = false

export const zonesRead = { queryKey: ["cloudflare", "zones"], queryFn: () => read<ZoneList>("cloudflare.zone.list"), retry }

export const zoneRead = (zone: string) => ({ queryKey: ["cloudflare", "zone", zone], queryFn: () => read<ZoneDetails>("cloudflare.zone.get", { zone }), retry })

export const recordsRead = (zone: string) => ({ queryKey: ["cloudflare", "records", zone], queryFn: () => read<RecordList>("cloudflare.record.list", { zone }), retry })

export const readExport = (zone: string) => read<ZoneExport>("cloudflare.zone.export", { zone })

export const isNotConnected = (error: Error | null) => error instanceof ApiError && error.code === "cloud.not_connected"
