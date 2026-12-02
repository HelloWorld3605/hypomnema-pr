import { Link, useNavigate } from "@tanstack/react-router"
import {
  Check,
  ChevronRight,
  CircleAlert,
  LoaderCircle,
  Mic,
  Search,
  Sparkles,
  UserRound,
} from "lucide-react"
import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"

import type { Meeting, MeetingDetail, MeetingItem } from "@/api/generated/types.gen"
import { deleteMeeting } from "@/api/generated/sdk.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ErrorAlert } from "@/components/error-alert"
import { PageHeader } from "@/components/page-header"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button, buttonVariants } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/ui/label"
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { toast } from "@/components/ui/toast"
import { cn } from "@/lib/utils"

import { captureSupport, openMeetingSources, sourceError } from "./meeting-capture"
import { PlayerProvider, TimeLink } from "./meeting-player"
import type { RecorderSnapshot } from "./meeting-recorder"
import {
  endMeeting,
  startRecording,
  useActiveMeeting,
  useRecorderValue,
  useRecordingFailure,
} from "./meeting-session"
import { usePlayingAt } from "./player-context"
import {
  clock,
  percent,
  providerName,
  sameVoice,
  stageOf,
  stepsOf,
  voiceKey,
  voiceOf,
  whenText,
  working,
  type Step,
} from "./meetings-state"
import { RecordingBar } from "./recording-bar"
import { SpeakerBadge } from "./speaker-badge"
import { SpeakerPicker } from "./speaker-picker"
import { WordFix } from "./word-fix"
import {
  recordingUrl,
  useMarkDone,
  useMeeting,
  useRefreshMeetings,
  useWriteNotes,
} from "./use-meetings"

// MeetingScreen is one meeting (issue #721): the player on top, then Summary and Transcript as tabs with "Write
// again" on the tab row, as Otter, Fireflies and Nojoin lay a meeting out (player, tabs) and Granola, Fireflies and
// Otter regenerate. While the recording is heard or written up, the steps
// show where it stands (Nojoin's stage texts, Meetily, MemoryOS); a failure says why and where to fix it. line opens
// the transcript at that line, marked (an Inbox item from the meeting; issue #1105).
export function MeetingScreen({ id, line }: { id: string; line?: number }) {
  const meeting = useMeeting(id)
  const d = meeting.data

  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <PageHeader title={<Crumbs here={d?.meeting.title ?? "Meeting"} />} />
      <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-10 sm:px-5">
        <div className="mx-auto flex w-full max-w-4xl flex-col gap-4 pt-2">
          {meeting.error ? (
            <Empty>
              <EmptyHeader>
                <EmptyTitle>This meeting could not be read</EmptyTitle>
                <EmptyDescription>It may have been deleted.</EmptyDescription>
              </EmptyHeader>
              <Link to="/meetings" className={buttonVariants({ variant: "outline", size: "sm" })}>
                Back to Meetings
              </Link>
            </Empty>
          ) : !d ? (
            <p className="py-10 text-center text-sm text-muted-foreground">Loading…</p>
          ) : d.meeting.state === "recording" ? (
            <>
              <Head meeting={d.meeting} />
              <Live detail={d} />
            </>
          ) : (
            <PlayerProvider src={recordingUrl(id)} durationMs={d.meeting.duration_ms}>
              {(player) => (
                <>
                  <Head meeting={d.meeting} />
                  {player}
                  {working(d.meeting) || stageOf(d.meeting) !== "ready" ? (
                    <Progress meeting={d.meeting} />
                  ) : null}
                  {d.meeting.state === "transcribed" && <Body detail={d} line={line} />}
                </>
              )}
            </PlayerProvider>
          )}
        </div>
      </div>
    </main>
  )
}

function Crumbs({ here }: { here: string }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <Link to="/meetings" className="text-muted-foreground hover:text-foreground">
        Meetings
      </Link>
      <ChevronRight className="size-3.5 shrink-0 text-muted-foreground/60" aria-hidden />
      <span className="truncate">{here}</span>
    </span>
  )
}

function Head({ meeting }: { meeting: Meeting }) {
  const navigate = useNavigate()
  const refresh = useRefreshMeetings()
  const speakers = meeting.speakers.map((s) => s.name).join(", ")

  return (
    <header className="flex items-start gap-3">
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <h2 className="text-2xl leading-tight font-semibold text-pretty">{meeting.title}</h2>
        <p className="text-sm text-muted-foreground">
          {whenText(meeting)}
          {speakers && ` · ${speakers}`}
        </p>
      </div>
      <ConfirmDialog
        trigger={
          <Button variant="outline" size="sm">
            Delete
          </Button>
        }
        title={`Delete ${meeting.title}?`}
        consequence="Its recording, transcript, notes and actions are deleted, and cannot be brought back."
        action="Delete meeting"
        run={() => deleteMeeting({ path: { meeting_id: meeting.id } })}
        onDone={async () => {
          await refresh()
          await navigate({ to: "/meetings" })
        }}
        done="Meeting deleted"
      />
    </header>
  )
}

const stepTone: Record<Step["state"], string> = {
  done: "text-done",
  now: "text-running",
  waiting: "text-muted-foreground",
  failed: "text-failed",
}

// Progress is where the meeting stands: its steps, and why one failed with where to fix it.
function Progress({ meeting }: { meeting: Meeting }) {
  const stage = stageOf(meeting)
  const failure =
    stage === "failed" ? meeting.failure : stage === "notes_failed" ? meeting.notes.failure : ""
  const title =
    stage === "transcribing"
      ? "Transcribing…"
      : stage === "writing"
        ? "Writing notes…"
        : stage === "failed"
          ? "The recording could not be heard"
          : "The notes could not be written"

  return (
    <Alert
      variant={failure ? "destructive" : "default"}
      aria-label="Progress"
      data-testid="meeting-progress"
    >
      {failure ? <CircleAlert /> : <LoaderCircle className="animate-spin" />}
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>
        <div className="flex flex-col gap-1.5">
          <ol className="flex flex-wrap gap-x-4 gap-y-1 text-xs">
            {stepsOf(meeting).map((s) => (
              <li key={s.name} className={cn("flex items-center gap-1", stepTone[s.state])}>
                {s.state === "done" ? (
                  <Check className="size-3" aria-hidden />
                ) : (
                  <span className="size-1.5 rounded-full bg-current" aria-hidden />
                )}
                {s.name}
              </li>
            ))}
          </ol>
          {failure && <p>{failure}</p>}
        </div>
      </AlertDescription>
    </Alert>
  )
}

type Tab = "summary" | "transcript"

function Body({ detail, line }: { detail: MeetingDetail; line?: number }) {
  const [tab, setTab] = useState<Tab>(line ? "transcript" : "summary")
  // fixed: a word was fixed in the transcript since the page opened, and the notes are as they were (issue #747).
  const [fixed, setFixed] = useState(false)

  return (
    <Tabs value={tab} onValueChange={(v) => setTab(v as Tab)}>
      <div className="flex flex-wrap items-center gap-2 border-b border-border/60 pb-2">
        <TabsList variant="line">
          <TabsTrigger value="summary">Summary</TabsTrigger>
          <TabsTrigger value="transcript">Transcript</TabsTrigger>
        </TabsList>
        <WriteAgain meeting={detail.meeting} />
      </div>
      {fixed && detail.meeting.notes.state !== "writing" && (
        <NotesBehind meeting={detail.meeting} onDone={() => setFixed(false)} />
      )}
      <TabsContent value="summary">
        <Summary detail={detail} />
      </TabsContent>
      <TabsContent value="transcript">
        <Transcript detail={detail} line={line} onFixed={() => setFixed(true)} />
      </TabsContent>
    </Tabs>
  )
}

// NotesBehind says the notes were written before a word was fixed and offers to write them again;
// the fix never rewrites them by itself, as MemoryOS keeps the minutes when a line is corrected.
function NotesBehind({ meeting, onDone }: { meeting: Meeting; onDone: () => void }) {
  const write = useWriteNotes(meeting.id)

  return (
    <div className="pt-3">
      <Alert data-testid="notes-behind">
        <Sparkles />
        <AlertTitle>The notes were written before your fix</AlertTitle>
        <AlertDescription>
          <div className="flex flex-wrap items-center gap-2">
            <span>Write them again to use the fixed words.</span>
            <Button
              size="sm"
              variant="outline"
              disabled={write.isPending}
              onClick={() =>
                write.mutate(
                  { path: { meeting_id: meeting.id } },
                  {
                    onSuccess: () => {
                      toast.add({ title: "Writing the notes again", type: "success" })
                      onDone()
                    },
                  },
                )
              }
            >
              Write again
            </Button>
            <Button size="sm" variant="ghost" onClick={onDone}>
              Not now
            </Button>
          </div>
          <ErrorAlert error={write.error} />
        </AlertDescription>
      </Alert>
    </div>
  )
}

// WriteAgain writes the notes again (Granola, Fireflies, Otter); they are sectioned by the meeting's topics (issue
// #771), so there is nothing to pick.
function WriteAgain({ meeting }: { meeting: Meeting }) {
  const write = useWriteNotes(meeting.id)
  const busy = meeting.notes.state === "writing" || write.isPending

  return (
    <div className="ms-auto flex items-center gap-2">
      <Button
        size="sm"
        variant="outline"
        disabled={busy}
        onClick={() =>
          write.mutate(
            { path: { meeting_id: meeting.id } },
            { onSuccess: () => toast.add({ title: "Writing the notes again", type: "success" }) },
          )
        }
      >
        <Sparkles data-icon="inline-start" />
        Write again
      </Button>
      {write.error && <span className="sr-only">{String(write.error)}</span>}
    </div>
  )
}

function Summary({ detail }: { detail: MeetingDetail }) {
  const notes = detail.meeting.notes
  const decisions = detail.items.filter((i) => i.kind === "decision")
  const actions = detail.items.filter((i) => i.kind === "action")
  const open = actions.filter((a) => !a.done).length

  if (notes.state !== "ready" && !notes.summary) {
    return (
      <p className="py-6 text-center text-sm text-muted-foreground">
        {notes.state === "failed" ? "No notes yet." : "The notes are being written."}
      </p>
    )
  }

  return (
    <div className="flex flex-col gap-3">
      <Card title="Summary">
        <p className="text-sm leading-relaxed text-pretty">{notes.summary || "—"}</p>
      </Card>
      {decisions.length > 0 && (
        <Card title="Decisions">
          <ul className="flex flex-col gap-1.5 text-sm">
            {decisions.map((d) => (
              <li key={d.id} className="flex flex-wrap items-baseline gap-x-2">
                <span>• {d.text}</span>
                {d.start_ms != null && <TimeLink ms={d.start_ms} />}
              </li>
            ))}
          </ul>
        </Card>
      )}
      <Card title={actions.length ? `Actions · ${open} open` : "Actions"}>
        {actions.length === 0 ? (
          <p className="text-sm text-muted-foreground">No actions were handed out.</p>
        ) : (
          <ul className="flex flex-col divide-y divide-border/60">
            {actions.map((a) => (
              <ActionRow key={a.id} meetingId={detail.meeting.id} action={a} />
            ))}
          </ul>
        )}
      </Card>
      {notes.sections
        .filter((s) => s.points.length > 0)
        .map((s) => (
          <Card key={s.title} title={s.title}>
            <ul className="flex list-disc flex-col gap-1 ps-5 text-sm">
              {s.points.map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
          </Card>
        ))}
      {notes.model && <p className="text-xs text-muted-foreground">Written by {notes.model}.</p>}
    </div>
  )
}

function Card({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="rounded-xl border bg-card px-4 py-3">
      <h2 className="mb-2 text-xs font-semibold tracking-wide text-muted-foreground uppercase">
        {title}
      </h2>
      {children}
    </section>
  )
}

function ActionRow({ meetingId, action }: { meetingId: string; action: MeetingItem }) {
  const mark = useMarkDone()
  const id = `action-${action.id}`

  return (
    <li className="flex items-start gap-3 py-2">
      <span className="flex pt-0.5">
        <Checkbox
          id={id}
          checked={action.done}
          disabled={mark.isPending}
          onCheckedChange={(done) =>
            mark.mutate({ path: { meeting_id: meetingId, item_id: action.id }, body: { done } })
          }
        />
      </span>
      <div className="flex min-w-0 flex-col gap-0.5">
        <Label htmlFor={id}>
          <span className={cn("font-normal", action.done && "text-muted-foreground line-through")}>
            {action.owner && <span className="font-semibold">{action.owner} · </span>}
            {action.text}
          </span>
        </Label>
        <span className="flex flex-wrap items-center gap-x-1.5 text-xs text-muted-foreground">
          {action.due ? `Due ${action.due}` : "No date"}
          {action.start_ms != null && (
            <>
              <span aria-hidden>·</span>
              <TimeLink ms={action.start_ms} />
            </>
          )}
        </span>
        {mark.error && <ErrorAlert error={mark.error} />}
      </div>
    </li>
  )
}

// Transcript is the lines with their voices' badges (issue #807) and their share of the talk (Otter's %). A voice's lines one
// after another are one turn under its name and the time it began, as Hyprnote shows a speaker's segment
// (apps/desktop/src/session/components/note-input/transcript/renderer/segment.tsx, segment-header.tsx; issue #799):
// the name is a picker that says who spoke (speaker-picker.tsx), the time a way to play from there; the line being
// played is marked. Each line keeps its own time, speaker and a way to fix a word heard wrong (word-fix.tsx), opened
// with what the owner selected in that line.
function Transcript({
  detail,
  line,
  onFixed,
}: {
  detail: MeetingDetail
  line?: number
  onFixed: () => void
}) {
  const [find, setFind] = useState("")
  const list = useRef<HTMLOListElement>(null)
  // The line asked for is brought into view once, when the transcript first shows it.
  useEffect(() => {
    if (line)
      list.current?.querySelector(`[data-line="${line}"]`)?.scrollIntoView({ block: "center" })
  }, [line])
  const picked = usePickedWords()
  const speakers = detail.meeting.speakers
  const at = usePlayingAt()
  const needle = find.trim().toLowerCase()
  const lines = needle
    ? detail.lines.filter((l) => l.text.toLowerCase().includes(needle))
    : detail.lines

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <ul aria-label="Speakers" className="flex flex-wrap gap-1.5">
          {speakers.map((s) => {
            const suggestion = detail.suggestions.find((g) => sameVoice(g, s))

            return (
              <li
                key={voiceKey(s)}
                className="flex items-center gap-1.5 rounded-lg border bg-card px-2 py-1 text-xs"
              >
                <SpeakerBadge speakers={speakers} voice={s} size="sm" />
                <span className="font-medium">{s.name}</span>
                <span className="text-muted-foreground tabular-nums">{percent(s.share)}</span>
                {suggestion && (
                  <span className="rounded-full border border-running/40 px-1.5 text-running">
                    {suggestion.name}?
                  </span>
                )}
              </li>
            )
          })}
        </ul>
        <div className="ms-auto w-full sm:w-56">
          <InputGroup>
            <InputGroupAddon>
              <Search />
            </InputGroupAddon>
            <InputGroupInput
              type="search"
              aria-label="Find in transcript"
              placeholder="Find in transcript…"
              value={find}
              onChange={(e) => setFind(e.target.value)}
            />
          </InputGroup>
        </div>
      </div>
      <ol
        ref={list}
        aria-label="Transcript"
        className="flex flex-col gap-3 rounded-xl border bg-card p-2"
      >
        {lines.length === 0 && (
          <li className="py-6 text-center text-sm text-muted-foreground">
            {needle ? "No line holds this." : "Nothing was heard."}
          </li>
        )}
        {turnsOf(lines).map((turn) => {
          const first = turn[0]!
          const voice = { track: first.track, label: first.speaker }
          const speaker = voiceOf(speakers, first)
          const name = speaker?.name ?? "Speaker"

          return (
            // A turn opens with its voice's badge in the margin and the name over what was said, as MemoryOS's
            // transcript (web/src/features/meetings/meeting-transcript.tsx; issue #807).
            <li key={first.n} data-testid="transcript-turn" className="flex items-start gap-1 ps-2">
              <span className="flex shrink-0 pt-1.5">
                <SpeakerBadge speakers={speakers} voice={voice} />
              </span>
              <div className="flex min-w-0 flex-1 flex-col">
                <div className="flex items-center gap-2 px-2 pt-1">
                  <SpeakerPicker meeting={detail} line={first}>
                    {/* Its own design, not a Button: the turn's speaker, underlined with dots to say it is changed
                      here, as MemoryOS's and the prototype's transcripts show it. */}
                    <button
                      type="button"
                      className="rounded-sm text-start text-sm font-semibold underline decoration-muted-foreground/50 decoration-dotted underline-offset-4 outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                      aria-label={`${name} said line ${first.n}; change`}
                    >
                      {name}
                    </button>
                  </SpeakerPicker>
                  <TimeLink ms={first.start_ms} quiet />
                </div>
                <ol className="flex flex-col">
                  {turn.map((l, i) => {
                    const now = at >= l.start_ms && at < l.end_ms

                    return (
                      <li
                        key={l.n}
                        data-testid="transcript-line"
                        aria-current={now || (l.n === line ? "location" : undefined)}
                        className={cn(
                          "group/line flex min-w-0 items-start gap-1 rounded-lg px-2 py-0.5",
                          now && "bg-muted",
                          l.n === line && !now && "ring-1 ring-ring/50",
                        )}
                      >
                        <p className="min-w-0 flex-1 text-sm leading-relaxed" data-line={l.n}>
                          {l.text}
                        </p>
                        {/* The line's own tools show when it is pointed at or focused, and always on a touch
                          screen, which cannot point (issue #799). */}
                        <div className="flex shrink-0 items-center gap-1 opacity-0 transition-opacity group-hover/line:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100">
                          {i > 0 && <TimeLink ms={l.start_ms} quiet />}
                          {i > 0 && (
                            <SpeakerPicker meeting={detail} line={l}>
                              <Button
                                variant="ghost"
                                size="icon-xs"
                                aria-label={`${name} said line ${l.n}; change`}
                              >
                                <UserRound />
                              </Button>
                            </SpeakerPicker>
                          )}
                          <WordFix
                            meeting={detail}
                            line={l}
                            selected={() => picked(l.n)}
                            onFixed={onFixed}
                          />
                        </div>
                      </li>
                    )
                  })}
                </ol>
              </div>
            </li>
          )
        })}
      </ol>
      <p className="text-xs text-muted-foreground">
        {detail.lines.length} lines · {clock(detail.meeting.duration_ms)} heard by{" "}
        {providerName(detail.meeting.provider ?? "")}
      </p>
    </div>
  )
}

// turnsOf groups lines that follow one another, in the order they were said, said by one voice into turns.
function turnsOf(lines: MeetingDetail["lines"]) {
  const turns: MeetingDetail["lines"][] = []

  for (const l of lines) {
    const last = turns.at(-1)
    if (last && last[0]!.speaker === l.speaker && last[0]!.track === l.track) last.push(l)
    else turns.push([l])
  }

  return turns
}

// Live is a meeting being recorded (issue #820): in the tab that records it, the recording bar over the lines as they
// are kept and what is being said; elsewhere, or after the recording stopped by itself, why, and Resume recording or
// End (no reference ends a meeting by itself; MemoryOS closes only an idle track).
function Live({ detail }: { detail: MeetingDetail }) {
  const active = useActiveMeeting()
  const recorder = active?.meetingId === detail.meeting.id ? active.recorder : undefined
  const previews = useRecorderValue(recorder, (s) => s.previews)

  return (
    <>
      {recorder ? (
        <RecordingBar
          meetingId={detail.meeting.id}
          recorder={recorder}
          kind={detail.meeting.kind ?? "in_person"}
        />
      ) : (
        <NotRecordingHere meeting={detail.meeting} />
      )}
      <LiveTranscript detail={detail} previews={previews} />
    </>
  )
}

// failureText says why a recording stopped by itself.
const failureText: Record<string, string> = {
  ended: "The meeting was ended.",
  too_long: "A track records at most five hours.",
  unavailable:
    "No speech-to-text provider can hear it live. Add a Soniox or ElevenLabs key on Settings → Gateway → Audio.",
  provider_failed: "The speech-to-text provider stopped answering.",
  connection: "The connection to the server was lost.",
}

function NotRecordingHere({ meeting }: { meeting: Meeting }) {
  const failure = useRecordingFailure()
  const cache = useQueryClient()
  const [busy, setBusy] = useState<"resume" | "end" | null>(null)
  const [error, setError] = useState<unknown>(null)
  const failed = failure?.meetingId === meeting.id ? failure.code : ""

  async function resume() {
    setBusy("resume")
    setError(null)
    try {
      // The microphone again, and online the tab: the clock goes on where the recording was kept.
      const online = meeting.kind === "online" && captureSupport() === "sharedAudio"
      const sources = await openMeetingSources(online ? "online" : "in_person").catch(
        (e: unknown) => {
          throw new Error(sourceError(e))
        },
      )
      await startRecording(
        meeting.id,
        [
          { track: "mic", stream: sources.microphone, offsetMs: meeting.duration_ms },
          ...(sources.tab
            ? [{ track: "tab" as const, stream: sources.tab, offsetMs: meeting.duration_ms }]
            : []),
        ],
        cache,
      )
    } catch (e) {
      setError(e)
    } finally {
      setBusy(null)
    }
  }

  async function end() {
    setBusy("end")
    setError(null)
    try {
      await endMeeting(meeting.id, cache)
      toast.add({ title: "Meeting ended", type: "success" })
    } catch (e) {
      setError(e)
    } finally {
      setBusy(null)
    }
  }

  return (
    <Alert data-testid="not-recording">
      <CircleAlert />
      <AlertTitle>{failed ? "The recording stopped" : "Not being recorded here"}</AlertTitle>
      <AlertDescription>
        <div className="flex flex-col gap-2">
          <p>
            {failed
              ? `${failureText[failed] ?? "It stopped."} What was said until then is kept.`
              : `This meeting was left recording at ${clock(meeting.duration_ms)}, maybe in a tab that was closed. Resume it here, or end it to write its notes.`}
          </p>
          <div className="flex flex-wrap gap-2">
            <Button size="sm" disabled={busy !== null} onClick={() => void resume()}>
              {busy === "resume" ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <Mic data-icon="inline-start" />
              )}
              Resume recording
            </Button>
            <Button size="sm" variant="outline" disabled={busy !== null} onClick={() => void end()}>
              {busy === "end" && <Spinner data-icon="inline-start" />}
              End meeting
            </Button>
          </div>
          <ErrorAlert error={error} />
        </div>
      </AlertDescription>
    </Alert>
  )
}

// LiveTranscript is the lines kept so far in the turn layout of the transcript (issue #799) with the voices' badges
// (issue #807), and under them what is being said, not yet final, on each track (MemoryOS's preview line). The page
// follows the end while the reader is there.
function LiveTranscript({
  detail,
  previews,
}: {
  detail: MeetingDetail
  previews: RecorderSnapshot["previews"]
}) {
  const speakers = detail.meeting.speakers
  const saying = (["tab", "mic"] as const).flatMap((track) => {
    const p = previews[track]

    return p?.text ? [{ track, ...p }] : []
  })
  const end = useRef<HTMLDivElement>(null)
  const count = detail.lines.length

  useEffect(() => {
    if (count > 0) end.current?.scrollIntoView({ block: "nearest" })
  }, [count])

  return (
    <ol aria-label="Live transcript" className="flex flex-col gap-3 rounded-xl border bg-card p-2">
      {count === 0 && saying.length === 0 && (
        <li className="py-6 text-center text-sm text-muted-foreground">
          The lines appear here as they are said.
        </li>
      )}
      {turnsOf(detail.lines).map((turn) => {
        const first = turn[0]!

        return (
          <li key={first.n} data-testid="transcript-turn" className="flex items-start gap-1 ps-2">
            <span className="flex shrink-0 pt-1.5">
              <SpeakerBadge
                speakers={speakers}
                voice={{ track: first.track, label: first.speaker }}
              />
            </span>
            <div className="flex min-w-0 flex-1 flex-col">
              <div className="flex items-center gap-2 px-2 pt-1">
                <span className="text-sm font-semibold">
                  {voiceOf(speakers, first)?.name ?? "Speaker"}
                </span>
                <span className="text-xs text-muted-foreground tabular-nums">
                  {clock(first.start_ms)}
                </span>
              </div>
              <ol className="flex flex-col">
                {turn.map((l) => (
                  <li key={l.n} data-testid="transcript-line" className="px-2 py-0.5">
                    <p className="text-sm leading-relaxed">{l.text}</p>
                  </li>
                ))}
              </ol>
            </div>
          </li>
        )
      })}
      {saying.map((p) => (
        <li
          key={p.track}
          data-testid="transcript-preview"
          className="flex items-start gap-1 ps-2 text-muted-foreground"
        >
          <span className="flex shrink-0 pt-1.5">
            <SpeakerBadge speakers={speakers} voice={{ track: p.track, label: p.speaker || "1" }} />
          </span>
          <p className="min-w-0 flex-1 px-2 pt-1 text-sm leading-relaxed italic">{p.text}…</p>
        </li>
      ))}
      <div ref={end} aria-hidden />
    </ol>
  )
}

// usePickedWords keeps the last words the owner selected inside one line of the transcript, as the selection is gone
// by the time the line's fix button is pressed on some browsers; picked(n) gives them once for line n, else "".
function usePickedWords() {
  const last = useRef<{ line: number; text: string } | null>(null)

  useEffect(() => {
    const keep = () => {
      const sel = document.getSelection()
      const text = sel?.toString().trim() ?? ""
      if (!sel || !text || sel.rangeCount === 0) return

      const start = sel.anchorNode?.parentElement?.closest("[data-line]")
      const end = sel.focusNode?.parentElement?.closest("[data-line]")
      if (start && start === end)
        last.current = { line: Number(start.getAttribute("data-line")), text }
    }

    document.addEventListener("selectionchange", keep)

    return () => document.removeEventListener("selectionchange", keep)
  }, [])

  return (n: number) => {
    const text = last.current?.line === n ? last.current.text.slice(0, 200) : ""
    last.current = null

    return text
  }
}
