import { render, screen } from "@testing-library/react"
import { expect, test } from "vitest"

import { Dialog, DialogContent, DialogTitle } from "./dialog"
import { Sheet, SheetContent, SheetTitle } from "./sheet"
import { Skeleton } from "./skeleton"
import { Spinner } from "./spinner"

test("Spinner and Skeleton honor prefers-reduced-motion", () => {
  const { container } = render(
    <div>
      <Spinner />
      <Skeleton />
    </div>,
  )

  const spinner = container.querySelector('[data-slot="spinner"]')
  const skeleton = container.querySelector('[data-slot="skeleton"]')
  expect(spinner?.getAttribute("class")).toContain("motion-reduce:animate-none")
  expect(skeleton?.getAttribute("class")).toContain("motion-reduce:animate-none")
})

test("Dialog and Sheet overlays honor prefers-reduced-motion", () => {
  render(
    <>
      <Dialog open>
        <DialogContent>
          <DialogTitle>Dialog title</DialogTitle>
        </DialogContent>
      </Dialog>
      <Sheet open>
        <SheetContent>
          <SheetTitle>Sheet title</SheetTitle>
        </SheetContent>
      </Sheet>
    </>,
  )

  expect(
    screen.getByText("Dialog title").closest('[data-slot="dialog-content"]')?.className,
  ).toContain("motion-reduce:animate-none")
  expect(
    screen.getByText("Sheet title").closest('[data-slot="sheet-content"]')?.className,
  ).toContain("motion-reduce:transition-none")
})
