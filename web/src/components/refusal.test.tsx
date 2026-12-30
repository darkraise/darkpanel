import { screen, waitFor } from "@testing-library/react"
import { expect, test } from "vitest"
import { renderWithProviders } from "@/test/utils"
import { Refusal } from "./refusal"

const LATER = "lock docker was taken by a later change"
const INSTEAD = "make the change you need instead"

test.each<[string, string, string[]]>([
  ["docker.compose.update of shop (change c2) is still running and holds the lock docker; try again when it has ended", "Another change is still running: Update a Compose project (shop). Try again when it has ended.", ["/changes/c2"]],
  // An older agent does not say what the change is of.
  ["docker.compose.update (change c2) is still running and holds the lock docker; try again when it has ended", "Another change is still running: Update a Compose project. Try again when it has ended.", ["/changes/c2"]],
  ["docker.compose.up of a (b) (change c2) needs repair and holds the lock docker; repair or release it, then try again", "Another change needs repair: Start a Compose project (a (b)). Repair or release it, then try again.", ["/changes/c2"]],
  ["another change waits for its confirmation and holds the lock ufw; confirm or revert it, then try again", "Another change waits for its confirmation. Confirm or revert it, then try again.", []],
  ["backup run nightly is still running and holds the lock compose:shop; try again when it has ended", "Backup run nightly is still running. Try again when it has ended.", []],
  [`${LATER}, docker.container.remove of web (change c3), which cannot be undone; ${INSTEAD}`, `A later change stands in the way: Remove a container (web). It cannot be undone: ${INSTEAD}.`, ["/changes/c3"]],
  [`${LATER}, docker.container.stop (change c3); undo that one first, or ${INSTEAD}`, `A later change stands in the way: Stop a container. Undo that one first, or ${INSTEAD}.`, ["/changes/c3"]],
  [`${LATER}, docker.network.create (change c3, a step of composite c4); undo or repair the composite first, or ${INSTEAD}`, `A later change stands in the way: Create a Docker network. It is a step of a larger change. Undo or repair that first, or ${INSTEAD}.`, ["/changes/c3", "/changes/c4"]],
  [`step ports (npm.x/v1 on host h1): ${LATER}`, "A later change stands in the way.", []],
  ["the network web is in use", "the network web is in use", []],
])("%s", async (text, said, links) => {
  const { container } = renderWithProviders(<p>{<Refusal text={text} />}</p>)
  await waitFor(() => expect(container.querySelector("p")?.textContent).toBe(said))
  expect(screen.queryAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(links)
})
