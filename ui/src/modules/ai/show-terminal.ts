/*
 * Which of its two sides the dock shows: the chat, or the person's
 * assistant terminal, once they have one. The dock keeps the choice, and a
 * screen that opens the terminal makes it before it opens the dock.
 */

export type Side = "chat" | "terminal";

const storageKey = "racksail.ai.side";

/** The event that has an open dock show the person's assistant terminal. */
const showEvent = "racksail:assistant-terminal";

/** The side the dock showed last, in this browser. */
export function storedSide(): Side | null {
  try {
    const side = localStorage.getItem(storageKey);
    return side === "chat" || side === "terminal" ? side : null;
  } catch {
    return null;
  }
}

export function keepSide(side: Side) {
  try {
    localStorage.setItem(storageKey, side);
  } catch {
    // The dock picks the side again next time.
  }
}

/** Has the dock show the person's assistant terminal, now or when it opens. */
export function showTerminal() {
  keepSide("terminal");
  window.dispatchEvent(new Event(showEvent));
}

/** Calls back when a screen has the dock show the terminal. */
export function onShowTerminal(callback: () => void): () => void {
  window.addEventListener(showEvent, callback);
  return () => window.removeEventListener(showEvent, callback);
}
