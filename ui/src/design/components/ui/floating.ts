// How popovers, tooltips and menus float above the page, which they share. The
// duration is their animation's: a transition would take it too, and move a
// tooltip from the window's corner, where it's measured, to its control.
export const floatingClasses =
  "z-50 rounded-md border border-border bg-popover text-popover-foreground shadow-md data-[state=closed]:animate-out data-[state=open]:animate-in data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95 transition-none duration-(--rs-motion-fast)";
