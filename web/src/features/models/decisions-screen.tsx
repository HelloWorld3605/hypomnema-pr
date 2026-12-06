import { useMutation } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import {
  BrainCog,
  Box,
  Coins,
  FlaskConical,
  GripVertical,
  KeyRound,
  Plus,
  Timer,
  type LucideIcon,
} from "lucide-react"
import { useState, type DragEvent, type KeyboardEvent, type ReactNode } from "react"

import "@/api/client"
import { setDecisionOrder, tryDecision } from "@/api/generated/sdk.gen"
import type { DecisionAnswer, DecisionModelLink, Decisions } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button, buttonVariants } from "@/components/ui/button"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import { Field, FieldLabel } from "@/components/ui/field"
import { Item, ItemActions, ItemContent, ItemDescription, ItemTitle } from "@/components/ui/item"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { ModelMark, ProviderMark } from "@/components/icons/model-mark"
import { ErrorAlert } from "@/components/error-alert"
import { DetailSkeleton } from "@/components/screen-skeleton"
import { SettingsPage, SettingsSection, SettingsTabs } from "@/components/settings-page"
import { MODELS_TABS } from "@/components/settings-search"
import { said } from "@/lib/said"

import {
  accountsText,
  answerRows,
  costText,
  curlOf,
  decisionState,
  exampleAsk,
  exampleState,
  paidTryNote,
  percentText,
  usageText,
} from "./decisions-state"
import { useDecisions, useShowDecisions } from "./use-models"
import { moved } from "./web-search-state"

// DecisionsScreen is Settings → Decisions (issue #1751): the decision models of /v1/systemone in the order a request
// without a model asks them, made as the Images page is (images-screen.tsx): a model is dragged by its handle on a
// desktop, and on a phone the order is set with `hypomnema decisions order`. Each row has its maker's mark and full
// name, its provider's mark and name (#1750), its state, what it is asked with and what it answered. Below, an
// example as 9Router's System One page has one (GenericExampleCard.js): the curl of a choice question, and "Try",
// which sends it with the owner's session and shows the answer; nothing is sent before it is pressed.
export function DecisionsScreen() {
  const decisions = useDecisions()

  return (
    <SettingsPage
      title="Decisions"
      description="How agents ask a decision model a bounded question: the models in the order a request asks them, whether each can answer now, and what each answered."
      tabs={
        <SettingsTabs items={MODELS_TABS} active="/settings/decisions" label="Models sections" />
      }
    >
      <ErrorAlert error={decisions.error} />
      {decisions.isPending ? (
        <DetailSkeleton />
      ) : (
        decisions.data && (
          <SettingsSection
            id="decision-models"
            icon={BrainCog}
            title="Decision models"
            note="A request that names no model asks them in this order, the next when one is limited or fails; drag a model by its handle to change it. A request that names a model asks only it."
          >
            <ModelList links={decisions.data.models} />
          </SettingsSection>
        )
      )}
      <SettingsSection
        id="decision-example"
        icon={FlaskConical}
        title="Example"
        note="What a tool sends with a gateway key that may make decisions. Try sends it with your session to the order above and shows the answer; it is recorded on the key named decisions."
      >
        <ExampleCard links={decisions.data?.models} />
      </SettingsSection>
    </SettingsPage>
  )
}

// useChange runs a change and shows the models the server answers with.
function useChange<T>(change: (input: T) => Promise<Decisions>, done: (input: T) => string) {
  const show = useShowDecisions()

  return useMutation({
    mutationFn: change,
    onSuccess: async (decisions, input) => {
      await show(decisions)
      said(done(input))
    },
  })
}

// modelName is what a model is called: its full name, else the name a request gives it.
function modelName(link: DecisionModelLink) {
  return link.model_name ?? link.model
}

// ModelList is the models in their order. One is dragged by its handle and dropped on another's place; the new order
// is sent at once and the server's answer shown.
function ModelList({ links }: { links: DecisionModelLink[] }) {
  const [dragged, setDragged] = useState<string | null>(null)
  const [over, setOver] = useState<string | null>(null)
  const order = links.map((l) => l.model)
  const reorder = useChange(
    async (models: string[]) => (await setDecisionOrder({ body: { models } })).data,
    (models) => {
      const first = links.find((l) => l.model === models[0])

      return first ? `${modelName(first)} is asked first` : "The order is kept"
    },
  )

  const drop = (to: string) => {
    const from = dragged
    setDragged(null)
    setOver(null)

    if (from && from !== to) reorder.mutate(moved(order, from, to))
  }

  const moveTo = (from: string, toIndex: number) => {
    if (reorder.isPending || toIndex < 0 || toIndex >= order.length) return
    const to = order[toIndex]
    if (to && to !== from) reorder.mutate(moved(order, from, to))
  }

  return (
    <div className="flex flex-col gap-2.5">
      <ErrorAlert error={reorder.error} />
      {links.map((link, index) => (
        <div
          key={link.model}
          data-dragging={dragged === link.model || undefined}
          data-over={(over === link.model && dragged !== link.model) || undefined}
          className="rounded-lg outline-offset-2 data-dragging:opacity-50 data-over:outline-2 data-over:outline-ring"
          onDragOver={(event: DragEvent) => {
            if (!dragged) return
            event.preventDefault()
            setOver(link.model)
          }}
          onDragLeave={() => setOver((now) => (now === link.model ? null : now))}
          onDrop={(event: DragEvent) => {
            event.preventDefault()
            drop(link.model)
          }}
        >
          <ModelRow
            link={link}
            order={index + 1}
            total={links.length}
            busy={reorder.isPending}
            onDragStart={() => setDragged(link.model)}
            onDragEnd={() => {
              setDragged(null)
              setOver(null)
            }}
            onMoveTo={(toIndex) => moveTo(link.model, toIndex)}
          />
        </div>
      ))}
    </div>
  )
}

// ModelRow is one model: its place, its maker's mark and full name, its state, its provider, what it is asked with
// and what it answered.
function ModelRow({
  link,
  order,
  total,
  busy,
  onDragStart,
  onDragEnd,
  onMoveTo,
}: {
  link: DecisionModelLink
  order: number
  total: number
  busy: boolean
  onDragStart: () => void
  onDragEnd: () => void
  onMoveTo: (toIndex: number) => void
}) {
  const name = modelName(link)
  const state = decisionState(link)
  const index = order - 1

  const handleKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (busy) return
    switch (event.key) {
      case "ArrowUp":
        if (index > 0) {
          event.preventDefault()
          onMoveTo(index - 1)
        }
        break
      case "ArrowDown":
        if (index < total - 1) {
          event.preventDefault()
          onMoveTo(index + 1)
        }
        break
      case "Home":
        if (index > 0) {
          event.preventDefault()
          onMoveTo(0)
        }
        break
      case "End":
        if (index < total - 1) {
          event.preventDefault()
          onMoveTo(total - 1)
        }
        break
    }
  }

  return (
    <div className={link.state === "unavailable" ? "opacity-70" : undefined}>
      <Item variant="muted" size="sm" aria-label={name}>
        {/* The handle is its own design: a grip that is dragged with a pointer or moved with Arrow keys. */}
        <button
          type="button"
          disabled={busy}
          aria-roledescription="reorder handle"
          draggable={!busy}
          onDragStart={(event) => {
            event.dataTransfer.effectAllowed = "move"
            event.dataTransfer.setData("text/plain", link.model)
            onDragStart()
          }}
          onDragEnd={onDragEnd}
          onKeyDown={handleKeyDown}
          className="-ms-1 cursor-grab self-start rounded-sm pt-0.5 text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring active:cursor-grabbing pointer-coarse:hidden"
          title="Drag or use Arrow Up/Down to change the order"
          aria-label={`Drag ${name} to change the order`}
        >
          <GripVertical className="size-4" aria-hidden />
        </button>
        <span
          className="self-start pt-0.5 text-xs text-muted-foreground tabular-nums"
          title="A request that names no model asks them in this order"
        >
          #{order}
        </span>
        <ModelMark name={link.model} className="size-5 shrink-0 self-start" />
        <ItemContent>
          <ItemTitle>
            {name}
            {link.free && <Badge variant="outline">Free</Badge>}
          </ItemTitle>
          <ItemDescription>
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Badge variant={state.tone} title={state.why}>
                {link.state === "resting" && <Timer aria-hidden />}
                {state.label}
              </Badge>
              {link.provider_name && (
                <span
                  className="inline-flex items-center gap-1 whitespace-nowrap"
                  title="Where it is asked"
                >
                  <ProviderMark kind={link.provider_kind ?? ""} className="size-3" />
                  {link.provider_name}
                </span>
              )}
              {/* The name and the usage may break, so that a long one keeps the row beside its mark on a phone. */}
              <span
                className="inline-flex min-w-0 items-center gap-1"
                title="The name a request gives it"
              >
                <Box className="size-3 shrink-0" aria-hidden />
                <span className="font-mono break-all">{link.model}</span>
              </span>
              {link.state !== "unavailable" && <Fact icon={KeyRound}>{accountsText(link)}</Fact>}
              <span
                className="inline-flex min-w-0 items-center gap-1"
                title="This control plane's decisions, by UTC day and month"
              >
                <Coins className="size-3 shrink-0" aria-hidden />
                <span className="tabular-nums">{usageText(link.usage)}</span>
              </span>
            </span>
          </ItemDescription>
        </ItemContent>
        {link.state === "not_set_up" && (
          <div className="self-start">
            <ItemActions>
              <Link
                to="/settings/models"
                className={buttonVariants({ variant: "ghost", size: "sm" })}
              >
                <Plus data-icon="inline-start" />
                Add a key
              </Link>
            </ItemActions>
          </div>
        )}
      </Item>
    </div>
  )
}

function Fact({
  icon: Icon,
  title,
  children,
}: {
  icon: LucideIcon
  title?: string
  children: ReactNode
}) {
  return (
    <span className="inline-flex items-center gap-1 whitespace-nowrap" title={title}>
      <Icon className="size-3" aria-hidden />
      {children}
    </span>
  )
}

// ExampleCard is a choice question about a conversation the owner may change, as a tool sends it, and "Try".
function ExampleCard({ links }: { links?: DecisionModelLink[] }) {
  const [state, setState] = useState(exampleState)
  const ask = exampleAsk(state)
  const curl = curlOf(window.location.origin, ask)
  const paidNote = paidTryNote(links)
  const attempt = useMutation({
    mutationFn: async (body: ReturnType<typeof exampleAsk>) => (await tryDecision({ body })).data,
  })

  return (
    <div className="flex flex-col gap-3">
      <Field>
        <FieldLabel htmlFor="decision-state">State</FieldLabel>
        <Textarea
          id="decision-state"
          value={state}
          rows={2}
          onChange={(event) => {
            setState(event.target.value)
            attempt.reset()
          }}
        />
      </Field>
      <CodeBlock size="sm">
        <CodeBlockHeader>
          <CodeBlockTitle>curl</CodeBlockTitle>
          <CodeBlockActions>
            <CodeBlockCopyButton value={curl} />
          </CodeBlockActions>
        </CodeBlockHeader>
        <CodeBlockContent>{curl}</CodeBlockContent>
      </CodeBlock>
      <div className="flex flex-wrap items-center gap-3">
        <Button
          disabled={attempt.isPending || state.trim() === ""}
          onClick={() => attempt.mutate(ask)}
        >
          {attempt.isPending && <Spinner data-icon="inline-start" />}
          Try
        </Button>
        {paidNote && (
          <p
            className={
              paidNote.kind === "will" ? "text-xs text-needs-you" : "text-xs text-muted-foreground"
            }
          >
            {paidNote.text}
          </p>
        )}
      </div>
      <ErrorAlert error={attempt.error} />
      {attempt.data && <AnswerCard answer={attempt.data} />}
    </div>
  )
}

// AnswerCard is the model's answer: each question's choice and its options' probabilities, the model and the cost.
function AnswerCard({ answer }: { answer: DecisionAnswer }) {
  return (
    <Item variant="outline" size="sm" aria-label="The answer">
      <ItemContent>
        {answerRows(answer).map((row) => (
          <div key={row.question} className="flex flex-col gap-1">
            <ItemTitle>
              <span className="font-mono text-muted-foreground">{row.question}</span>
              {row.choice && <span>{row.choice}</span>}
              {row.confidence !== undefined && (
                <Badge variant="outline">{percentText(row.confidence)} confident</Badge>
              )}
            </ItemTitle>
            {row.options.length > 0 && (
              <ItemDescription>
                <span className="flex flex-wrap gap-x-3 gap-y-1 tabular-nums">
                  {row.options.map((o) => (
                    <span key={o.option}>
                      {o.option} {percentText(o.probability)}
                    </span>
                  ))}
                </span>
              </ItemDescription>
            )}
          </div>
        ))}
        <ItemDescription>
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="inline-flex items-center gap-1 whitespace-nowrap">
              <ModelMark name={answer.model} className="size-3" />
              <span className="font-mono">{answer.model}</span>
            </span>
            <Fact icon={Coins} title="What the answer cost, as its provider said">
              {costText(answer.usage.cost)}
            </Fact>
          </span>
        </ItemDescription>
      </ItemContent>
    </Item>
  )
}
