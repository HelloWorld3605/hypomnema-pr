import { useId } from "react"

import { cn } from "@/lib/utils"

import { look } from "./agent-look"
import { faceBox, faceCentre, mascotEyes } from "./mascot-bodies"

// The picture leaves a margin around the face box (mascot-motion.ts: VIEW_SPAN is the box and 15 a side).
const margin = 15
const viewBox = `${-margin} ${-margin} ${faceBox + 2 * margin} ${faceBox + 2 * margin}`

// AgentAvatar is an agent's face: OpenMausBot's mascot (Apache License 2.0, https://github.com/milind-soni/
// OpenMausBot; src/components/CursorAvatar.tsx draws it, src/components/Avatar.tsx makes the gradient from a
// colour), one of its bodies filled with one of its colours, with the idle eyes. Changed: it is drawn still, with
// no expressions, gaze or motion, and the body and colour come from the agent's name where OpenMausBot stores
// what the person picked (owner, 2026-11-11: an avatar at random). When working is true, a subtle spinning ring
// encircles the avatar (Rakazo packages/ui-web/src/bot-avatar.tsx:128-150).
export function AgentAvatar({
  name,
  className,
  working = false,
}: {
  name: string
  className?: string
  working?: boolean
}) {
  const id = useId()
  const { body, color } = look(name)
  const [x, y, scale] = body.anchor

  const mascot = (
    <svg viewBox={viewBox} className={working ? "size-full" : className} aria-hidden>
      <defs>
        <linearGradient id={`${id}-fill`} x1="1" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor={`color-mix(in srgb, ${color} 45%, #ffffff)`} />
          <stop offset="55%" stopColor={color} />
          <stop offset="100%" stopColor={`color-mix(in srgb, ${color} 58%, #000000)`} />
        </linearGradient>
        <clipPath id={`${id}-clip`} transform={body.fit}>
          <path d={body.d} />
        </clipPath>
      </defs>
      <path d={body.d} transform={body.fit} fill={`url(#${id}-fill)`} />
      <g clipPath={`url(#${id}-clip)`}>
        <g
          transform={`translate(${x} ${y}) scale(${scale}) translate(${-faceCentre[0]} ${-faceCentre[1]})`}
          className="fill-white"
        >
          {mascotEyes.map((d) => (
            <path key={d} d={d} />
          ))}
        </g>
      </g>
    </svg>
  )

  if (!working) return mascot

  return (
    <span
      data-working="true"
      className={cn("relative inline-flex shrink-0 items-center justify-center", className)}
    >
      {mascot}
      <svg
        data-testid="working-ring"
        className="pointer-events-none absolute -inset-1 animate-spin [animation-duration:2.4s]"
        viewBox="0 0 48 48"
        fill="none"
        aria-hidden
      >
        <circle
          cx="24"
          cy="24"
          r="22"
          className="stroke-running"
          strokeWidth="2.8"
          strokeLinecap="round"
          strokeDasharray="45 80"
        />
      </svg>
    </span>
  )
}

// AvatarName is an agent or a Bot as a choice shows it, in a picker's list and its closed box alike: its face, then
// its name. A thing that has a mark is shown with it (docs/conventions.md); t3code's model picker puts the
// provider's mark before each model (apps/web/src/components/chat/ProviderModelPicker.tsx), as the chat's tabs
// show the Bot's face.
export function AvatarName({ name }: { name: string }) {
  return (
    <span className="flex items-center gap-2">
      <AgentAvatar name={name} className="size-4 shrink-0" />
      {name}
    </span>
  )
}
