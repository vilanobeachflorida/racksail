import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

/** A key or key combination, as in a shortcut. */
export function Kbd({ className, ...props }: ComponentProps<"kbd">) {
  return (
    <kbd
      data-slot="kbd"
      className={cn(
        "inline-flex h-5 min-w-5 items-center justify-center rounded-sm border border-border bg-muted px-1 font-mono font-medium text-muted-foreground text-xs",
        className,
      )}
      {...props}
    />
  );
}
