import { Tooltip as TooltipPrimitive } from "radix-ui";
import type { ComponentProps, ReactNode } from "react";
import { cn } from "@/lib/utils";
import { floatingClasses } from "./floating";

export const TooltipProvider = TooltipPrimitive.Provider;

/**
 * A short label shown on hover and focus. It names icon-only controls for
 * people who see them; the control still needs its own aria-label.
 */
export function Tooltip({
  content,
  children,
  side = "top",
  delayDuration,
}: {
  content: ReactNode;
  children: ReactNode;
  side?: ComponentProps<typeof TooltipPrimitive.Content>["side"];
  delayDuration?: number;
}) {
  return (
    <TooltipPrimitive.Root {...(delayDuration === undefined ? {} : { delayDuration })}>
      <TooltipPrimitive.Trigger asChild>{children}</TooltipPrimitive.Trigger>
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
  );
}
