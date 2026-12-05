import { createRouter } from "@tanstack/react-router"

import { RouteErrorView } from "@/components/route-error"
import { routeTree } from "@/routeTree.gen"

export const router = createRouter({
  routeTree,
  defaultPreload: "intent",
  scrollRestoration: true,
  defaultErrorComponent: RouteErrorView,
})

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router
  }
}
