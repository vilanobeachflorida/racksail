/** A terminal that goes on while no screen shows it. */
export interface Kept {
  close: () => void;
}

// By the names they are kept under. The registry is apart from the
// terminals themselves, so ending them doesn't load xterm.js.
const kept = new Map<string, Kept>();

/** The terminal kept under a name, if there is one. */
export function keptTerminal(name: string): Kept | undefined {
  return kept.get(name);
}

/** Keeps a terminal under a name, ending the one kept under it before. */
export function keepTerminal(name: string, terminal: Kept) {
  const before = kept.get(name);
  kept.set(name, terminal);
  if (before !== terminal) {
    before?.close();
  }
}

/** Ends the terminal kept under a name. */
export function endKeptTerminal(name: string) {
  const terminal = kept.get(name);
  kept.delete(name);
  terminal?.close();
}

/** Ends every kept terminal, as when whoever opened them signs out. */
export function endKeptTerminals() {
  for (const name of [...kept.keys()]) {
    endKeptTerminal(name);
  }
}
