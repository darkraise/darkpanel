import { screen } from "@testing-library/react"
import { expect, test } from "vitest"
import { Refusal } from "@/components/refusal"
import { renderWithProviders } from "@/test/utils"
import * as fx from "./fixtures"
import { ReviewFailure } from "./refusal"

test("the page that a refusal ends with is a link", () => {
  const { container, unmount } = renderWithProviders(<p><Refusal text={fx.refused.proxiedInUse.message} /></p>)
  expect(container.querySelector("p")!.textContent).toBe("derp.example.com is in use by the DERP server of vps-1, which cannot pass Cloudflare's proxy; managed on the page DERP")
  expect(screen.getByRole("link", { name: "DERP" }).getAttribute("href")).toBe("/derp")
  unmount()
  renderWithProviders(<Refusal text={fx.refused.longest.message} />)
  expect(screen.getByRole("link", { name: "Panel exposure" }).getAttribute("href")).toBe("/hosts/01JE00000000000000000000H1/panel")
})

test("no other text becomes a link", () => {
  const texts = [fx.refused.name.message, 'managed on the page "Evil" (https://example.org/x)', 'a; managed on the page "Evil" (//example.org)', 'a; managed on the page "Evil" (javascript:alert)']
  const { container } = renderWithProviders(<>{texts.map((t) => <p key={t}><Refusal text={t} /></p>)}</>)
  expect(screen.queryByRole("link")).toBeNull()
  expect([...container.querySelectorAll("p")].map((p) => p.textContent)).toEqual(texts)
})

test("a review has words for what Cloudflare answered, and the controller's own for the rest", () => {
  const said = (failure: { code: string; message: string; cause?: string }) => {
    const { unmount } = renderWithProviders(<ReviewFailure failure={{ ...failure, fields: [] }} />)
    const text = screen.getByRole("alert").textContent
    unmount()
    return text
  }
  expect(said(fx.ended.lost.error)).toBe("Cloudflare did not say whether it stored the change. Open the change to check.")
  expect(said(fx.ended.differs.error)).toBe("Cloudflare stored the record differently: TTL 300, not 60")
  expect(said({ code: "cloud.rate_limited", message: "Provider rate limit" })).toBe("Cloudflare was asked too often. Try again in 5 minutes.")
  expect(said(fx.refused.inUse)).toMatch(/^panel\.example\.com is in use by the panel, .*; managed on the page Panel exposure$/)
})
