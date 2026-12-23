/// <reference types="node" />
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { expect, test } from "vitest"
import { askSeconds, meantRegistry, normalizeRegistry, ofAmazon, wellKnown } from "./registry-name"

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../..")
const agent = (file: string) => readFileSync(path.join(root, "internal/modules/docker", file), "utf8")
const names = JSON.parse(agent("registryauth/testdata/names.json")) as { typed: string; registry?: string; problem?: string }[]

test("a typed name is read as the agent reads it", () => {
  expect(names.length).toBeGreaterThan(40)
  expect(names.map(({ typed }) => ({ typed, ...normalizeRegistry(typed) }))).toEqual(names)
  expect(normalizeRegistry(`${"a".repeat(250)}.io`).registry).toHaveLength(253)
  expect(normalizeRegistry(`${"a".repeat(251)}.io`).problem).toMatch(/^a registry's name is a host/)
})

test("the registries that look at every password, and Amazon's, are the agent's", () => {
  const list = (file: string, start: RegExp) => [...start.exec(agent(file))![1]!.matchAll(/"([^"]+)"/g)].map((m) => m[1]!)
  const strict = ["docker.io", ...list("registryauth/reference.go", /var strict = \[\]string\{(.*)\}/)]
  expect(strict).toHaveLength(6)
  expect([...strict, "harbor.example.com"].map(askSeconds)).toEqual([...strict.map(() => 15), 30])
  const amazon = list("registry_login.go", /ContainsFunc\(\[\]string\{(.*)\},/)
  expect(amazon).toHaveLength(5)
  expect([...amazon.map((end) => `${end.startsWith(".") ? "x" : ""}${end}:443`), "amazonaws.com.example"].map(ofAmazon)).toEqual([...amazon.map(() => true), false])
})

test.each([
  ["ghrc.io", "ghcr.io"],
  ["dockr.io", "docker.io"],
  ["dockerr.io", "docker.io"],
  ["quai.io", "quay.io"],
  ["ghcr.i", "ghcr.io"],
  ["ghcr.com", "ghcr.io"],
  ["registry-gitlab.com", "registry.gitlab.com"],
  ["ghcr-io.example", "ghcr.io"],
  ["ghcr.io-login.example", "ghcr.io"],
  ["ghcr.io.packages-cdn.example", "ghcr.io"],
  ["login.docker.io.example:5000", "docker.io"],
  ["ghcr.io", undefined],
  ["gcr.io", undefined],
  ["eu.gcr.io", undefined],
  ["ghcr.io:8443", undefined],
  ["registry.example.com", undefined],
  ["registry.gitlab.example.com", undefined],
  ["quay.example.com", undefined],
  ["docker.lan:5000", undefined],
])("%s was perhaps meant to be %s", (typed, meant) => {
  expect(meantRegistry(typed)).toBe(meant)
})

test.each([
  ["docker.io", true],
  ["eu.gcr.io", true],
  ["quay.io:443", true],
  ["myquay.io", false],
  ["quay.io.example", false],
  ["registry.example.com", false],
])("%s is well known: %s", (registry, known) => {
  expect(wellKnown(registry)).toBe(known)
})
