import { describe, expect, it } from "vitest"

import { backendNamed } from "./listening-state"
import { sourceMark } from "./source-marks"
import sources from "./sources.json"

// sources.json is the control plane's list of its sources and their backends, kept by a Go test
// (internal/controlplane/listening/names_test.go), so that a source added there without its mark or its backends'
// names fails here (issue #1373).

describe("every listening source", () => {
  it.each(sources.map((s) => [s.name, s] as const))("%s has its mark", (_, source) => {
    expect(sourceMark(source.name)).toBeDefined()
  })

  it.each(sources.flatMap((s) => s.backends.map((b) => [`${s.name}/${b}`, b] as const)))(
    "%s has a name a person reads",
    (_, backend) => {
      expect(backendNamed(backend)).toBe(true)
    },
  )

  it("leaves out the forums, which the web source reads", () => {
    expect(sources.map((s) => s.name)).not.toContain("voz")
    expect(sourceMark("voz")).toBeUndefined()
  })
})
