import { Bot, Clock, Sparkles, X } from "lucide-react"

import { cn } from "@/lib/utils"

import type { ComposerMentionOption, ComposerSkillOption } from "./use-composer-triggers"

// Floating `/` skills and `@` mentions popover + removable skill chip, after rakazo's
// composer-mentions.tsx (apps/web/src/pages/shell/composer/composer-mentions.tsx:21-164) and
// composer-parts.tsx (apps/web/src/pages/shell/composer/composer-parts.tsx:57-206).

export function ComposerTriggerMenu({
  listboxId,
  openKind,
  slashOptions,
  mentionOptions,
  activeIndex,
  onHighlight,
  onPickSkill,
  onPickMention,
}: {
  listboxId: string
  openKind: "slash" | "mention" | null
  slashOptions: readonly ComposerSkillOption[]
  mentionOptions: readonly ComposerMentionOption[]
  activeIndex: number
  onHighlight: (index: number) => void
  onPickSkill: (skill: ComposerSkillOption) => void
  onPickMention: (mention: ComposerMentionOption) => void
}) {
  if (!openKind) return null

  return (
    <div
      id={listboxId}
      // Custom rich suggestion popup for the textarea combobox.
      // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
      role="listbox"
      aria-label={openKind === "slash" ? "Skills" : "Mentions"}
      data-testid={openKind === "slash" ? "slash-picker" : "mention-picker"}
      className="relative z-20 mb-2 max-h-60 animate-in overflow-y-auto rounded-xl border border-border bg-popover p-1 text-popover-foreground shadow-md duration-150 fade-in-0 slide-in-from-bottom-1 motion-reduce:animate-none"
    >
      {openKind === "slash"
        ? slashOptions.map((skill, index) => {
            const highlighted = index === activeIndex

            return (
              <button
                id={`${listboxId}-option-${index}`}
                key={skill.name}
                type="button"
                // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
                role="option"
                aria-selected={highlighted}
                aria-label={`Skill ${skill.name}`}
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => onPickSkill(skill)}
                onMouseMove={() => onHighlight(index)}
                className={cn(
                  "flex w-full cursor-pointer items-center gap-2.5 rounded-lg px-3 py-2 text-start text-sm transition-colors hover:bg-accent hover:text-accent-foreground motion-reduce:transition-none",
                  highlighted && "bg-accent text-accent-foreground",
                )}
              >
                <Sparkles className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium text-foreground">/{skill.name}</span>
                  {skill.description && (
                    <span className="block truncate text-xs text-muted-foreground">
                      {skill.description}
                    </span>
                  )}
                </span>
              </button>
            )
          })
        : mentionOptions.map((mention, index) => {
            const highlighted = index === activeIndex
            const Icon = mention.kind === "routine" ? Clock : Bot

            return (
              <button
                id={`${listboxId}-option-${index}`}
                key={`${mention.kind}:${mention.id}`}
                type="button"
                // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
                role="option"
                aria-selected={highlighted}
                aria-label={
                  mention.subtitle ? `@${mention.name}, ${mention.subtitle}` : `@${mention.name}`
                }
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => onPickMention(mention)}
                onMouseMove={() => onHighlight(index)}
                className={cn(
                  "flex w-full cursor-pointer items-center gap-2.5 rounded-lg px-3 py-2 text-start text-sm transition-colors hover:bg-accent hover:text-accent-foreground motion-reduce:transition-none",
                  highlighted && "bg-accent text-accent-foreground",
                )}
              >
                <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium text-foreground">
                    @{mention.name}
                  </span>
                  {mention.subtitle && (
                    <span className="block truncate text-xs text-muted-foreground">
                      {mention.subtitle}
                    </span>
                  )}
                </span>
              </button>
            )
          })}
    </div>
  )
}

export function ComposerSkillChip({
  skill,
  onRemove,
}: {
  skill: ComposerSkillOption
  onRemove: () => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-1.5 px-4 pt-3">
      <span
        data-testid="skill-chip"
        className="inline-flex max-w-full items-center gap-1.5 rounded-full bg-accent px-2.5 py-1 text-xs font-medium text-foreground"
      >
        <Sparkles className="size-3 shrink-0 text-muted-foreground" aria-hidden="true" />
        <span className="truncate">/{skill.name}</span>
        <button
          type="button"
          aria-label={`Remove skill ${skill.name}`}
          onClick={onRemove}
          className="cursor-pointer rounded-full p-0.5 text-muted-foreground transition-colors hover:text-foreground motion-reduce:transition-none"
        >
          <X className="size-3" />
        </button>
      </span>
    </div>
  )
}
