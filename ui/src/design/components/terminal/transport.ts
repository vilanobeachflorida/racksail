/**
 * The connection behind a terminal: a shell on the server, reached over a
 * WebSocket. Output arrives as frames of text or bytes; input, the
 * terminal's own answers and size changes go out as small JSON messages:
 *
 *   {"type":"input","data":"ls\r"}
 *   {"type":"answer","data":"\u001b[1;1R"}
 *   {"type":"resize","cols":120,"rows":32}
 */
export interface TerminalTransport {
  /** Sends what someone typed. */
  send: (data: string) => void;
  /** Sends what the terminal tells a program by itself, which nobody typed. */
  answer: (data: string) => void;
  resize: (cols: number, rows: number) => void;
  onData: (listener: (data: string | Uint8Array) => void) => () => void;
  /** Called once the connection is open. */
  onOpen: (listener: () => void) => () => void;
  /** Called when the connection ends, with the server's reason if it gave one. */
  onClose: (listener: (reason: string) => void) => () => void;
  close: () => void;
}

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

/** A transport over a WebSocket; relative URLs are resolved against the panel. */
export function webSocketTransport(
  url: string,
  base: string = window.location.href,
): TerminalTransport {
  const target = new URL(url, base);
  target.protocol =
    target.protocol === "https:" ? "wss:" : target.protocol === "http:" ? "ws:" : target.protocol;
  const socket = new WebSocket(target);
  socket.binaryType = "arraybuffer";
  const data = new Listeners<[string | Uint8Array]>();
  const opened = new Listeners<[]>();
  const closed = new Listeners<[string]>();
  const queue: string[] = [];
  socket.addEventListener("open", () => {
    for (const message of queue.splice(0)) {
      socket.send(message);
    }
    opened.emit();
  });
  socket.addEventListener("message", (event: MessageEvent) => {
    data.emit(
      typeof event.data === "string" ? event.data : new Uint8Array(event.data as ArrayBuffer),
    );
  });
  socket.addEventListener("close", (event: CloseEvent) => closed.emit(event.reason));
  const post = (message: object) => {
    const text = JSON.stringify(message);
    if (socket.readyState === WebSocket.OPEN) {
      socket.send(text);
    } else if (socket.readyState === WebSocket.CONNECTING) {
      queue.push(text);
    }
  };
  return {
    send: (input) => post({ type: "input", data: input }),
    answer: (input) => post({ type: "answer", data: input }),
    resize: (cols, rows) => post({ type: "resize", cols, rows }),
    onData: (listener) => data.add(listener),
    onOpen: (listener) => opened.add(listener),
    onClose: (listener) => closed.add(listener),
    close: () => socket.close(1000),
  };
}

/**
 * A terminal that opens in two steps: it asks the panel for a ticket,
 * which the panel only gives to who may open it, and then opens the
 * ticket's WebSocket. What it sends and the terminal's size wait for the
 * WebSocket; a ticket that can't be had closes the terminal with what went
 * wrong.
 */
export function ticketTransport(
  ask: () => Promise<{ url: string }>,
  describe: (error: unknown) => string,
  base: string = window.location.href,
): TerminalTransport {
  const data = new Listeners<[string | Uint8Array]>();
  const opened = new Listeners<[]>();
  const closed = new Listeners<[string]>();
  const waiting: ((to: TerminalTransport) => void)[] = [];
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
      for (const sending of waiting.splice(0)) {
        sending(inner);
      }
    },
    (error: unknown) => {
      if (!done) {
        done = true;
        closed.emit(describe(error));
      }
    },
  );
  const once = (sending: (to: TerminalTransport) => void) => {
    if (inner) {
      sending(inner);
    } else {
      waiting.push(sending);
    }
  };
  return {
    send: (input) => once((to) => to.send(input)),
    answer: (input) => once((to) => to.answer(input)),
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
