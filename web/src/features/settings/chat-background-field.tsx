import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ImageOff } from "lucide-react"
import { useRef } from "react"

import { putChatBackground } from "@/api/generated/sdk.gen"
import { Field, FieldTitle } from "@/components/ui/field"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import {
  chatBackgroundOf,
  chatBackgrounds,
  useChatBackgroundOptions,
} from "@/features/chat/chat-background-preference"
import { cn } from "@/lib/utils"

export function ChatBackgroundField() {
  const options = useChatBackgroundOptions()
  const preference = useQuery(options)
  const cache = useQueryClient()
  const saving = useRef(false)
  const save = useMutation({
    mutationFn: async (id: (typeof chatBackgrounds)[number]["id"]) => {
      await cache.cancelQueries({ queryKey: options.queryKey })
      return (await putChatBackground({ body: { id } })).data
    },
    onSuccess: (saved) => cache.setQueryData(options.queryKey, saved),
    onSettled: () => {
      saving.current = false
    },
  })
  // Show a pending choice immediately. A refused write reveals the last saved choice again.
  const saved = preference.isError ? undefined : preference.data?.id
  const selected = chatBackgroundOf(save.isPending ? save.variables : saved).id

  return (
    <Field>
      <FieldTitle id="chat-background-label">Chat background</FieldTitle>
      <RadioGroup
        aria-labelledby="chat-background-label"
        aria-busy={preference.isPending || save.isPending}
        disabled={preference.isPending}
        value={selected}
        onValueChange={(value) => {
          const id = chatBackgroundOf(value).id
          if (id === selected || saving.current) return

          saving.current = true
          save.mutate(id)
        }}
        style={{ gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 6.25rem), 1fr))" }}
      >
        {chatBackgrounds.map(({ id, name }) => {
          const itemId = `chat-bg-${id}`
          const checked = selected === id

          return (
            <label
              key={id}
              htmlFor={itemId}
              className={cn(
                "block min-w-0 cursor-pointer overflow-hidden rounded-lg border bg-card text-center text-xs outline-none hover:border-ring/60 has-focus-visible:ring-2 has-focus-visible:ring-ring",
                checked && "border-ring ring-1 ring-ring",
              )}
            >
              <span className="relative flex aspect-video items-center justify-center overflow-hidden bg-muted">
                {id === "none" ? (
                  <ImageOff aria-hidden="true" className="size-5 text-muted-foreground" />
                ) : (
                  <img
                    className="size-full object-cover"
                    src={`/chat-backgrounds/thumbnails/${id}.webp`}
                    alt=""
                    width={256}
                    height={144}
                    draggable={false}
                  />
                )}
                <span className="absolute end-1.5 top-1.5">
                  <RadioGroupItem id={itemId} value={id} aria-label={name} />
                </span>
              </span>
              <span className="block px-1 py-2">{name}</span>
            </label>
          )
        })}
      </RadioGroup>
      {save.isError && (
        <p role="alert" className="text-sm text-destructive">
          Could not save chat background.
        </p>
      )}
    </Field>
  )
}
