import { NetworkWords } from "./i18n";
import { PendingChange, PendingDialog } from "./pending";

// The countdown's words are the network screens', which load with it, so
// what every screen loads for it until a change waits is only the watch.

/** The countdown in front of every screen, with its words. */
export function CountdownDialog() {
  return (
    <NetworkWords>
      <PendingDialog />
    </NetworkWords>
  );
}

/** The banner of a change waiting to be kept, with its words, for the home card. */
export function CountdownBanner() {
  return (
    <NetworkWords>
      <PendingChange />
    </NetworkWords>
  );
}
