import { lazy, Suspense } from "react";
import { Skeleton } from "@/design/components/ui/skeleton";
import type { ResourceContext } from "@/modules/types";

// The tabs that bring a large part of the design system load as they open,
// so an app's or a stack's screen doesn't wait for it: the console brings
// the terminal, and the compose file the code editor.
const Console = lazy(() => import("./console-tab"));
const Compose = lazy(() => import("./compose-tab"));

const loading = <Skeleton className="h-96 w-full" />;

/** A shell in a container of an app or a stack, loaded when its tab opens. */
export function ConsoleTab(props: ResourceContext) {
  return (
    <Suspense fallback={loading}>
      <Console {...props} />
    </Suspense>
  );
}

/** A stack's compose file, loaded when its tab opens. */
export function ComposeTab(props: ResourceContext) {
  return (
    <Suspense fallback={loading}>
      <Compose {...props} />
    </Suspense>
  );
}
