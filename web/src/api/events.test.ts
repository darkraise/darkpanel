import { QueryClient, QueryObserver, type QueryKey } from "@tanstack/react-query"
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest"
import { refetchAfter } from "@/lib/change-end"
import { EvtSource } from "@/test/evt-source"
import { makeChange } from "@/test/utils"
import { connectEvents, followChanges } from "./events"

const cached: QueryKey[] = [
  ["hosts"],
  ["audit"],
  ["changes"],
  ["changes", { hostId: "h1" }],
  ["change", "c1"],
  ["change", "c2"],
  ["steps", "c1"],
  ["resource", "h1", "hostinfo.summary"],
  ["resource", "h2", "hostinfo.summary"],
  ["tokens"],
  ["monitors", "list"],
  ["cloudflare", "zones"],
  ["wireguard", "networks"],
  ["wireguard-ask", "hosts", ""],
  ["headscale-ask", "h1", "join"],
  ["plan", "core.token.revoke", "t1"],
]

const refetched = cached.filter((key) => !["plan", "wireguard-ask", "headscale-ask"].includes(String(key[0])))

// evtConnect connects a client whose cache holds every key of cached, and
// returns it with the fake stream it opened.
function evtConnect() {
  const client = new QueryClient()
  for (const key of cached) client.setQueryData(key, {})
  let source: EvtSource | undefined
  const close = connectEvents(client, (url) => {
    source = new EvtSource(url)
    return source as unknown as EventSource
  })
  if (source === undefined) throw new Error("connectEvents opened no stream")
  return { client, source, close }
}

// evtInvalidated lists the cached keys whose queries are invalidated.
function evtInvalidated(client: QueryClient): QueryKey[] {
  return cached.filter((key) => client.getQueryState(key)?.isInvalidated === true)
}

describe("connectEvents", () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  test("opens one stream at /api/v1/events and closes it", () => {
    const { source, close } = evtConnect()
    expect(EvtSource.instances).toEqual([source])
    expect(source.url).toBe("/api/v1/events")
    expect(source.closed).toBe(false)
    close()
    expect(source.closed).toBe(true)
  })

  test.each<[string, unknown, QueryKey[]]>([
    [
      "change",
      { hostId: "h1", changeId: "c1", action: "demo.item.add", state: "completed", updatedAt: "2026-10-22T12:00:00Z" },
      [["audit"], ["changes"], ["changes", { hostId: "h1" }], ["change", "c1"], ["monitors", "list"], ["wireguard", "networks"]],
    ],
    ["composite.step", { changeId: "c1", stepId: "s1", state: "confirmed", childChangeId: "k1" }, [["change", "c1"], ["steps", "c1"]]],
    ["host", { hostId: "h1", online: false }, [["hosts"]]],
    [
      "module",
      { hostId: "h1", moduleId: "hostinfo", enabled: false, available: true },
      [["hosts"], ["resource", "h1", "hostinfo.summary"]],
    ],
    ["reset", {}, refetched],
  ])("a %s event invalidates the queries it names", (type, data, want) => {
    const { client, source } = evtConnect()
    source.emit(type, data)
    expect(evtInvalidated(client)).toEqual(cached.filter((key) => want.some((w) => JSON.stringify(w) === JSON.stringify(key))))
  })

  test.each([
    ["cloudflare.record.create", "completed", true],
    ["cloudflare.record.create", "failed", true],
    ["cloudflare.record.create", "reverted", true],
    ["panel.exposure.add", "completed", true],
    ["cloudflare.record.create", "applying", false],
    ["cloudflare.record.create", "undoing", false],
    ["panel.exposure.add", "awaiting_confirmation", false],
    ["npm.expose.container", "completed", false],
    ["cloudflared.item.add", "completed", false],
  ])("a change of %s that is %s makes what was read at Cloudflare stale: %s", (action, state, stale) => {
    const { client, source } = evtConnect()
    source.emit("change", { hostId: "", changeId: "c1", action, state, updatedAt: "2026-12-22T12:00:00Z" })
    expect(client.getQueryState(["cloudflare", "zones"])?.isInvalidated).toBe(stale)
    expect(client.getQueryState(["change", "c1"])?.isInvalidated).toBe(true)
    expect(client.getQueryState(["hosts"])?.isInvalidated).toBe(false)
  })

  test("an end that the dialog of a change told as well is read at Cloudflare once, whoever is first", () => {
    const { client, source } = evtConnect()
    const zones = ["cloudflare", "zones"]
    const stale = (tell: () => void) => {
      client.setQueryData(zones, {})
      tell()
      return client.getQueryState(zones)!.isInvalidated
    }
    const stream = (state: string) => stale(() => source.emit("change", { hostId: "", changeId: "c1", action: "cloudflare.record.create", state, updatedAt: "2026-12-22T12:00:00Z" }))
    const dialog = (state: string, id = "c1") => stale(() => refetchAfter(client, { id, state }, [["cloudflare"]]))
    expect([dialog("needs_repair"), stream("needs_repair")]).toEqual([true, false])
    // What follows is another end, also when it is called the same.
    expect(["undoing", "needs_repair", "undoing", "reverted", "reverted"].map(stream)).toEqual([false, true, false, true, false])
    expect([dialog("reverted"), dialog("reverted", "c2")]).toEqual([false, true])
    // A dialog that shows nothing of Cloudflare leaves that to the stream, and has its own read each time.
    for (const time of ["first", "again"]) {
      client.setQueryData(["resource", "h1", "hostinfo.summary"], {})
      refetchAfter(client, { id: "c1", state: "failed" }, [["resource", "h1"]])
      expect(client.getQueryState(["resource", "h1", "hostinfo.summary"])!.isInvalidated, time).toBe(true)
    }
    expect(stream("failed")).toBe(true)
  })

  test.each<[string, string]>([
    ["change", "{not json"],
    ["change", "{}"],
    ["change", "5"],
    ["change", '["c1"]'],
    ["change", '{"changeId":"c1"}'],
    ["composite.step", "null"],
    ["composite.step", '{"changeId":7}'],
    ["module", '{"hostId":1}'],
    ["host", '"h1"'],
  ])("a %s event with data %s refetches everything", (type, data) => {
    const { client, source } = evtConnect()
    source.emit(type, data)
    expect(evtInvalidated(client)).toEqual(refetched)
  })

  test("uses the browser's EventSource without a factory", () => {
    const close = connectEvents(new QueryClient())
    expect(EvtSource.instances.map((s) => s.url)).toEqual(["/api/v1/events"])
    close()
    expect(EvtSource.instances[0]?.closed).toBe(true)
  })

  test("the end of a change reads what is shown of the containers and jobs of its host", () => {
    const { client, source } = evtConnect()
    const keys: QueryKey[] = [["resource", "h1", "docker.containers"], ["resource", "h1", "docker.volumes"], ["resource", "h1", "docker.container", "x"], ["resource", "h1", "jobs.job.list"], ["resource", "h1", "hostinfo.summary"], ["resource", "h2", "docker.containers"]]
    for (const key of keys) client.setQueryData(key, {})
    const stale = () => keys.map((key) => client.getQueryState(key)?.isInvalidated)
    const change = (state: string) => source.emit("change", { hostId: "h1", changeId: "c1", action: "stacks.stack.deploy", state, updatedAt: "2026-12-27T12:00:00Z" })
    change("applying")
    expect(stale()).toEqual([false, false, false, false, false, false])
    change("completed")
    expect(stale()).toEqual([true, true, true, true, false, false])
  })

  test("a tab that nobody looks at reads no Docker list when a change ends", () => {
    const { client, source } = evtConnect()
    const read = vi.fn(() => Promise.resolve({}))
    const observer = new QueryObserver(client, { queryKey: ["resource", "h1", "docker.volumes"], queryFn: read, initialData: {}, staleTime: Infinity })
    const unsubscribe = observer.subscribe(() => undefined)
    const seen = vi.spyOn(document, "visibilityState", "get")
    const end = (id: string) => source.emit("change", { hostId: "h1", changeId: id, action: "docker.volume.remove", state: "completed", updatedAt: "2026-12-27T12:00:00Z" })
    seen.mockReturnValue("hidden")
    end("c1")
    expect(read).not.toHaveBeenCalled()
    seen.mockReturnValue("visible")
    end("c2")
    expect(read).toHaveBeenCalledTimes(1)
    unsubscribe()
    seen.mockRestore()
  })

  test("a reset leaves plan queries alone", () => {
    const { client, source } = evtConnect()
    source.emit("reset", {})
    expect(client.getQueryState(["plan", "core.token.revoke", "t1"])?.isInvalidated).toBe(false)
    expect(evtInvalidated(client)).toEqual(refetched)
  })

  test("reopens a stream the browser closed after one second", () => {
    const { source } = evtConnect()
    source.fail()
    expect(EvtSource.instances).toHaveLength(1)
    vi.advanceTimersByTime(1000)
    expect(EvtSource.instances).toHaveLength(2)
    expect(EvtSource.instances[1]?.url).toBe("/api/v1/events")
  })

  test("a reopened stream refetches when it opens", () => {
    const { client, source } = evtConnect()
    source.fail()
    vi.advanceTimersByTime(1000)
    EvtSource.instances[1]?.emit("open", {})
    expect(evtInvalidated(client)).toEqual(refetched)
  })

  test("a reopened stream refetches on its first open only", () => {
    const { client, source } = evtConnect()
    source.fail()
    vi.advanceTimersByTime(1000)
    const reopened = EvtSource.instances[1]
    if (reopened === undefined) throw new Error("no stream was reopened")
    reopened.emit("open", {})
    expect(evtInvalidated(client)).toEqual(refetched)
    for (const key of cached) client.setQueryData(key, {})
    // The browser's own reconnect sends the last id, so nothing is missed.
    reopened.emit("open", {})
    expect(evtInvalidated(client)).toEqual([])
  })

  test("backs off from one second to thirty, and from one again after an open", () => {
    const { source } = evtConnect()
    let current = source
    const reopen = (wait: number) => {
      current.fail()
      const n = EvtSource.instances.length
      vi.advanceTimersByTime(wait - 1)
      expect(EvtSource.instances).toHaveLength(n)
      vi.advanceTimersByTime(1)
      expect(EvtSource.instances).toHaveLength(n + 1)
      const next = EvtSource.instances[n]
      if (next === undefined) throw new Error("no stream was reopened")
      current = next
    }
    for (const wait of [1000, 2000, 4000, 8000, 16_000, 30_000, 30_000]) reopen(wait)
    current.emit("open", {})
    reopen(1000)
    reopen(2000)
  })

  test("closing before the reopen timer fires opens nothing more", () => {
    const { source, close } = evtConnect()
    source.fail()
    close()
    vi.runAllTimers()
    expect(EvtSource.instances).toHaveLength(1)
  })
})

describe("followChanges", () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  test("reads a running change that is shown until it ends, then what the end alters", async () => {
    const client = new QueryClient()
    const change = (state: string) => makeChange("databases.instance.create", null, { hostId: "h1", state })
    let state = "applying"
    const read = vi.fn(() => Promise.resolve(change(state)))
    const old = vi.fn(() => Promise.resolve(change("completed")))
    const shown = new QueryObserver(client, { queryKey: ["change", "c1"], queryFn: read, initialData: change("applying"), staleTime: Infinity }).subscribe(() => undefined)
    const ended = new QueryObserver(client, { queryKey: ["change", "c0"], queryFn: old, initialData: change("completed"), staleTime: Infinity }).subscribe(() => undefined)
    client.setQueryData(["changes"], {})
    client.setQueryData(["steps", "c1"], {})
    const stop = followChanges(client)

    await vi.advanceTimersByTimeAsync(3000)
    expect(read).toHaveBeenCalledTimes(1)
    expect(client.getQueryState(["changes"])?.isInvalidated).toBe(false)
    expect(client.getQueryState(["steps", "c1"])?.isInvalidated).toBe(true)

    state = "completed"
    await vi.advanceTimersByTimeAsync(3000)
    expect(client.getQueryData(["change", "c1"])).toMatchObject({ state: "completed" })
    expect(client.getQueryState(["changes"])?.isInvalidated).toBe(true)

    const reads = read.mock.calls.length
    await vi.advanceTimersByTimeAsync(9000)
    expect(read).toHaveBeenCalledTimes(reads)
    expect(old).not.toHaveBeenCalled()
    stop()
    shown()
    ended()
  })

  test("a tab that nobody looks at waits, and so does a stopped one", async () => {
    const client = new QueryClient()
    const running = makeChange("docker.compose.restart", null, { state: "applying" })
    const read = vi.fn(() => Promise.resolve(running))
    const shown = new QueryObserver(client, { queryKey: ["change", "c1"], queryFn: read, initialData: running, staleTime: Infinity }).subscribe(() => undefined)
    const seen = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden")
    const stop = followChanges(client)
    await vi.advanceTimersByTimeAsync(9000)
    expect(read).not.toHaveBeenCalled()
    seen.mockReturnValue("visible")
    await vi.advanceTimersByTimeAsync(3000)
    expect(read).toHaveBeenCalledTimes(1)
    stop()
    await vi.advanceTimersByTimeAsync(9000)
    expect(read).toHaveBeenCalledTimes(1)
    seen.mockRestore()
    shown()
  })
})
