import { Progress as ProgressPrimitive } from "radix-ui";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

/** How far along something is, such as a job; without a value it shows that work goes on. */
export function Progress({
  className,
  value,
  tone = "accent",
  ...props
}: ComponentProps<typeof ProgressPrimitive.Root> & {
  tone?: "accent" | "success" | "warning" | "danger";
}) {
  const fill = {
    accent: "bg-primary",
    success: "bg-success",
    warning: "bg-warning",
    danger: "bg-danger",
  }[tone];
  const known = typeof value === "number";
  return (
    <ProgressPrimitive.Root
      data-slot="progress"
      value={value}
      className={cn("relative h-1.5 w-full overflow-hidden rounded-full bg-muted", className)}
      {...props}
    >
      <ProgressPrimitive.Indicator
        className={cn(
          "h-full transition-[width] duration-(--rs-motion-normal)",
          fill,
          known ? "rounded-full" : "w-1/3 animate-pulse",
        )}
        style={known ? { width: `${Math.max(0, Math.min(100, value ?? 0))}%` } : undefined}
      />
    </ProgressPrimitive.Root>
  );
}
