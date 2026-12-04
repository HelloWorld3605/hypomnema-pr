import { useEffect, useState } from "react"

// useNow ticks while active (every second by default), for the durations a page shows (the Team page's, a docked Task's).
export function useNow(active = true, intervalMs = 1000) {
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => setNow(Date.now()), intervalMs)

    return () => window.clearInterval(timer)
  }, [active, intervalMs])

  return now
}
