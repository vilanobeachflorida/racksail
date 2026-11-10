import { type TerminalTransport, webSocketTransport } from "@/design/components/terminal";
import type { TerminalTicket } from "./api";

type Listener<T extends unknown[]> = (...args: T) => void;

class Listeners<T extends unknown[]> {
  private items = new Set<Listener<T>>();

  add(listener: Listener<T>): () => void {
    this.items.add(listener);
    return () => this.items.delete(listener);
  }

  emit(...args: T): void {
    for (const listener of this.items) {
      listener(...args);
    }
  }
}

/**
 * A terminal that opens in two steps: it asks the panel for a ticket,
 * which the panel only gives to who may open it, and then opens the
 * ticket's WebSocket. What is typed and the terminal's size wait for the
 * WebSocket; a ticket that can't be had closes the terminal with what went
 * wrong.
 */
export function ticketTransport(
  ask: () => Promise<TerminalTicket>,
  describe: (error: unknown) => string,
  base: string = window.location.href,
): TerminalTransport {
  const data = new Listeners<[string | Uint8Array]>();
  const opened = new Listeners<[]>();
  const closed = new Listeners<[string]>();
  const waiting: string[] = [];
  let size: [number, number] | null = null;
  let inner: TerminalTransport | null = null;
  let done = false;
  ask().then(
    (ticket) => {
      if (done) {
        return;
      }
      inner = webSocketTransport(ticket.url, base);
      inner.onData((d) => data.emit(d));
      inner.onOpen(() => opened.emit());
      inner.onClose((reason) => closed.emit(reason));
      if (size) {
        inner.resize(size[0], size[1]);
      }
      for (const input of waiting.splice(0)) {
        inner.send(input);
      }
    },
    (error: unknown) => {
      if (!done) {
        done = true;
        closed.emit(describe(error));
      }
    },
  );
  return {
    send: (input) => {
      if (inner) {
        inner.send(input);
      } else {
        waiting.push(input);
      }
    },
    resize: (cols, rows) => {
      size = [cols, rows];
      inner?.resize(cols, rows);
    },
    onData: (listener) => data.add(listener),
    onOpen: (listener) => opened.add(listener),
    onClose: (listener) => closed.add(listener),
    close: () => {
      done = true;
      inner?.close();
    },
  };
}
