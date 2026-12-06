import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"

import { ArtifactPanel } from "./artifact-panel"

// ArtifactFullScreen is an artifact over the whole window (issue #402): from the panel's ⤢ on a desktop, where Esc
// and ⤡ go back to the panel, and from the card on a phone, as OpenMausBot's phone views show a page in the same
// frame filling the screen.
export function ArtifactFullScreen({
  id,
  rev,
  onRev,
  onClose,
  onExit,
}: {
  id: string
  rev?: number
  onRev: (rev: number | undefined) => void
  onClose: () => void
  // onExit goes back to the panel beside the chat; absent on a phone, which has none.
  onExit?: () => void
}) {
  const back = onExit ?? onClose

  return (
    <Dialog open onOpenChange={(open) => !open && back()}>
      <DialogContent size="screen" showCloseButton={false} aria-label="Artifact, full screen">
        <span className="sr-only">
          <DialogTitle>Artifact, full screen</DialogTitle>
        </span>
        <ArtifactPanel
          id={id}
          rev={rev}
          onRev={onRev}
          where="full"
          onFullScreen={onExit}
          onClose={onClose}
        />
      </DialogContent>
    </Dialog>
  )
}
