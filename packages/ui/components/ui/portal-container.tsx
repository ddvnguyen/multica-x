"use client"

import * as React from "react"

/**
 * Where overlay primitives portal to.
 *
 * Portals default to `document.body`, which is the right answer for an ordinary
 * page but wrong for a surface that renders its styles inside a shadow root or
 * another scoped container: the popup leaves the container and arrives
 * unstyled. A host that owns such a container provides it here, and every
 * primitive below passes it to Base UI's `container` prop.
 *
 * `null` means "no host container" and keeps Base UI's own default.
 */
const PortalContainerContext = React.createContext<HTMLElement | null>(null)

// Non-React consumers (e.g. tiptap suggestion renderers built outside React)
// cannot read the context. The provider records its container here so they can
// resolve it imperatively (M-1027).
const portalContainerStack: HTMLElement[] = []

export function getPortalContainer(): HTMLElement | null {
  return portalContainerStack[portalContainerStack.length - 1] ?? null
}

export function PortalContainerProvider({
  container,
  children,
}: {
  container: HTMLElement | null
  children: React.ReactNode
}) {
  React.useEffect(() => {
    if (container) portalContainerStack.push(container)
    return () => {
      if (container) {
        const idx = portalContainerStack.lastIndexOf(container)
        if (idx !== -1) portalContainerStack.splice(idx, 1)
      }
    }
  }, [container])

  return (
    <PortalContainerContext.Provider value={container}>
      {children}
    </PortalContainerContext.Provider>
  )
}

/** The host container overlays portal into, or `null` for `document.body`. */
export function usePortalContainer(): HTMLElement | null {
  return React.use(PortalContainerContext)
}
