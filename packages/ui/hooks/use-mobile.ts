import * as React from "react"

const MOBILE_BREAKPOINT = 768
// Tailwind `md`. Below it the nav is a sheet and list/detail surfaces fold to
// one column. From here up to `lg` the nav stays a docked column but starts
// collapsed (see SIDEBAR_AUTO_COLLAPSE_QUERY), which leaves a foldable's inner
// screen or a tablet enough reading width for both panes.
const COMPACT_BREAKPOINT = 768
// Tailwind `lg`. From here up a detail page has room for the ~320px properties
// sidebar beside a readable column. Below it a landscape phone (780x360) gives
// the sidebar a third of the screen and the reading column the rest.
const SIDEBAR_BREAKPOINT = 1024

function useIsBelow(breakpoint: number) {
  const [isBelow, setIsBelow] = React.useState<boolean | undefined>(undefined)

  React.useEffect(() => {
    const mql = window.matchMedia(`(max-width: ${breakpoint - 1}px)`)
    const onChange = () => {
      setIsBelow(window.innerWidth < breakpoint)
    }
    mql.addEventListener("change", onChange)
    setIsBelow(window.innerWidth < breakpoint)
    return () => mql.removeEventListener("change", onChange)
  }, [breakpoint])

  return !!isBelow
}

export function useIsMobile() {
  return useIsBelow(MOBILE_BREAKPOINT)
}

export function useIsCompact() {
  return useIsBelow(COMPACT_BREAKPOINT)
}

export function useHasRoomForSidebar() {
  return !useIsBelow(SIDEBAR_BREAKPOINT)
}

/**
 * Synchronous twin of `useHasRoomForSidebar` for the first paint.
 *
 * `useIsBelow` only answers after mount, so a pane whose initial open state is
 * read from the saved layout would open on a narrow viewport and then animate
 * itself shut on the first effect. Server rendering has no viewport: it
 * answers "has room" and the client corrects on mount.
 */
export function hasRoomForSidebar() {
  return typeof window === "undefined" || window.innerWidth >= SIDEBAR_BREAKPOINT
}
