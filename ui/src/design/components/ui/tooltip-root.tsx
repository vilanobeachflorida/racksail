import { Tooltip as TooltipPrimitive } from "radix-ui";
import { useLayoutEffect, useRef, useSyncExternalStore } from "react";
import { cn } from "@/lib/utils";
import { floatingClasses } from "./floating";
import type { LoadedTooltipProps } from "./tooltip";

/**
 * A tooltip once the tooltips' code has loaded: Radix's, with its button
 * where the plain one was. Each has a provider of its own, since it can't
 * be one the whole panel shares without the panel loading this first;
 * skipping the wait right after another tooltip closed is the shared
 * timing's to say.
 */
export default function LoadedTooltip({
  content,
  children,
  side,
  delayDuration,
  timing,
  had,
}: LoadedTooltipProps) {
  const { skip, skipDelayDuration } = timing;
  const skipping = useSyncExternalStore(skip.subscribe, skip.skipping, skip.skipping);
  const trigger = useRef<HTMLButtonElement>(null);
  // The plain button had the focus, which mounting this one in its place
  // took, unless it has moved on since.
  useLayoutEffect(() => {
    if (had === "focus" && (document.activeElement ?? document.body) === document.body) {
      trigger.current?.focus();
    }
    if (had === "pointer") {
      skip.report(true, skipDelayDuration);
    }
  }, [had, skip, skipDelayDuration]);
  return (
    <TooltipPrimitive.Provider delayDuration={delayDuration} skipDelayDuration={0}>
      <TooltipPrimitive.Root
        defaultOpen={had === "pointer"}
        delayDuration={skipping ? 0 : delayDuration}
        onOpenChange={(open) => skip.report(open, skipDelayDuration)}
      >
        <TooltipPrimitive.Trigger asChild ref={trigger}>
          {children}
        </TooltipPrimitive.Trigger>
        <TooltipPrimitive.Portal>
          <TooltipPrimitive.Content
            data-slot="tooltip-content"
            side={side}
            sideOffset={6}
            className={cn(
              floatingClasses,
              "max-w-64 border-transparent bg-foreground px-2 py-1 text-background text-xs",
            )}
          >
            {content}
          </TooltipPrimitive.Content>
        </TooltipPrimitive.Portal>
      </TooltipPrimitive.Root>
    </TooltipPrimitive.Provider>
  );
}
