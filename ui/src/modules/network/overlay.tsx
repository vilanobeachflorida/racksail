import { lazy, Suspense } from "react";
import { usePendingWatch } from "./hooks";

// The dialog and its words load once a change waits, so what every screen
// loads for the countdown is only the watch.
const Countdown = lazy(async () => ({ default: (await import("./countdown")).CountdownDialog }));

/**
 * The countdown of a network change waiting to be kept, in front of every
 * screen, wherever the change was made: on a network screen or a generic
 * one, from the command bar, by the assistant or from the command line.
 */
export default function NetworkOverlay() {
  const pending = usePendingWatch();
  if (!pending) {
    return null;
  }
  return (
    <Suspense fallback={null}>
      <Countdown />
    </Suspense>
  );
}
