import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import type { UnsavedGuard } from "@/hooks/use-unsaved-guard"

// Confirmation dialog shown when TanStack Router blocks an in-app navigation due to unsaved edits.
export function UnsavedChangesDialog({ guard }: { guard: UnsavedGuard }) {
  return (
    <AlertDialog
      open={guard.open}
      onOpenChange={(open) => {
        if (!open) guard.stay()
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Leave with unsaved changes?</AlertDialogTitle>
          <AlertDialogDescription>
            You have unsaved changes. Leaving this page will discard them.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={guard.stay}>Stay</AlertDialogCancel>
          <AlertDialogAction variant="destructive" onClick={guard.proceed}>
            Leave without saving
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
