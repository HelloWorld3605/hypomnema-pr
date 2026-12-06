import { UserRound } from "lucide-react"

import { SettingsSection } from "@/components/settings-page"

import { MemoryEditor } from "./memory-editor"
import { useOwnerMemory, useSetOwnerMemory } from "./use-memory"

// AboutYouSection is the memory about the owner that every worker and Bot gets (issue #21), as OpenMausBot's "About
// me" under its settings, which every bot reads: how he works, his language, his standing rules. Agents add to it
// as they learn; he edits it here, on General (issue #1377).
export function AboutYouSection() {
  const memory = useOwnerMemory()
  const save = useSetOwnerMemory()

  return (
    <SettingsSection
      id="about-you"
      icon={UserRound}
      title="About you"
      note="What every agent and Bot knows about you. They add to it as they learn; you can edit it."
    >
      {memory.error ? (
        <p className="py-6 text-sm text-destructive">This memory could not be read.</p>
      ) : !memory.data || typeof memory.data.memory !== "string" ? (
        <p className="py-6 text-sm text-muted-foreground">Loading…</p>
      ) : (
        <MemoryEditor
          id="owner-memory"
          label="Memory"
          memory={memory.data.memory}
          entries={memory.data.entries}
          limit={memory.data.memory_limit ?? 0}
          writer="An agent"
          help="One entry a line: how you work, your language, rules for every agent. Workers get it in their first message, Bots from their next chat on. Keep no secret in it."
          save={{
            mutate: (text, { onSuccess }) =>
              save.mutate(text, { onSuccess: (m) => onSuccess(m.memory) }),
            isPending: save.isPending,
            error: save.error,
            reset: save.reset,
          }}
        />
      )}
    </SettingsSection>
  )
}
