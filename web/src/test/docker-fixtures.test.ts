import { expect, test } from "vitest"
import { dockerStates } from "@/modules/firewall/fixtures"
import { problems, schemaOf } from "./schema-check"

const output = schemaOf("firewall.docker", "output")

test.each(Object.entries(dockerStates))("the state %s is what firewall.docker answers", (_, docker) => {
  // What is undefined is not sent.
  expect(problems(output, JSON.parse(JSON.stringify(docker)))).toEqual([])
})
