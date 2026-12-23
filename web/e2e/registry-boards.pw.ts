import { expect } from "@playwright/test"
import { m12Now } from "../src/modules/m12-fixtures"
import { walkBoards } from "./board-walk"

// The boards of the registry sign-ins.
walkBoards({
  name: "registry",
  boards: ["tab", "form", "offer", "help"],
  now: m12Now,
  scroll: ["Docker containers"],
  // No draft holds a text that its field left out.
  async prepare(_, states) {
    for (const form of await states.filter({ hasText: "several lines pasted" }).all()) {
      await form.getByLabel("Password or token").evaluate((el) => {
        const clipboardData = new DataTransfer()
        clipboardData.setData("text", "a password\nand more")
        el.dispatchEvent(new ClipboardEvent("paste", { clipboardData, bubbles: true, cancelable: true }))
      })
      await expect(form.getByRole("alert")).toHaveText("The pasted text has several lines and was left out: a password is one line")
    }
  },
})
