import { createRootRoute, Outlet, useRouterState } from "@tanstack/react-router"
import { useEffect } from "react"

import { LoginScreen } from "@/features/auth/login-screen"
import { checkSession, useSession } from "@/features/auth/session"
import { RouteErrorView, RouteNotFoundView } from "@/components/route-error"
import { SidebarProvider } from "@/components/ui/sidebar"
import { AppDrawer, LiveUpdates } from "@/features/shell/app-shell"
import { rememberAppPage } from "@/lib/back-from-settings"

export const Route = createRootRoute({
  component: RootLayout,
  errorComponent: RouteErrorView,
  notFoundComponent: RouteNotFoundView,
})

// The whole window; each screen lays out its own sidebar and header, as t3code's AppSidebarLayout. Without a
// session, the sign-in screen; nothing while the server is asked whether there is one. shadcn's SidebarProvider
// holds whether a phone's drawer is open, for the header's ≡ and the drawer (issue #604).
function RootLayout() {
  // A view-only link's page (issue #745) is opened by whoever has the link: no session is asked for, and no shell.
  const shared = useRouterState({ select: (s) => s.location.pathname.startsWith("/s/") })

  if (shared) {
    return (
      <div className="flex h-dvh w-full bg-background">
        <Outlet />
      </div>
    )
  }

  return <SignedInLayout />
}

function SignedInLayout() {
  const session = useSession()
  const href = useRouterState({ select: (s) => s.location.href })

  // Settings' "Back to app" returns to the last page outside it (issue #747).
  useEffect(() => rememberAppPage(href), [href])

  useEffect(() => {
    void checkSession()
  }, [])

  return (
    <SidebarProvider defaultOpen={sidebarWasOpen()}>
      <div className="flex h-dvh w-full bg-background">
        {session === "signed-in" && (
          <>
            <LiveUpdates />
            <AppDrawer />
            <Outlet />
          </>
        )}
        {session === "signed-out" && <LoginScreen />}
      </div>
    </SidebarProvider>
  )
}

// sidebarWasOpen reads back what SidebarProvider wrote in its cookie when the sidebar was last hidden or shown, as
// shadcn's guide has a layout pass the cookie as defaultOpen; open unless it was hidden (issue #941).
function sidebarWasOpen() {
  return !document.cookie.split("; ").includes("sidebar_state=false")
}
