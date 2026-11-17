// Speaks HTTP/1.1 on a socket by hand for the SDK's tests, to send what
// the panel's client sends and what a broken one might: bodies in chunks of
// any size, several requests on one connection, and bodies that never end.
import { connect } from "node:net";
import { setImmediate as tick } from "node:timers/promises";

/** One answer on a connection: its status and its body. */
export interface RawAnswer {
  status: number;
  body: Buffer;
}

/**
 * Returns a request as it goes on the wire, with its body whole or in
 * chunks; an open body lacks the last chunk, as from a client still
 * sending.
 */
export function rawRequest(method: string, path: string, body: Buffer = Buffer.alloc(0), opts: { chunked?: boolean; keepAlive?: boolean; chunks?: Buffer[]; open?: boolean } = {}): Buffer {
  let head = `${method} ${path} HTTP/1.1\r\nHost: addon\r\nContent-Type: application/json\r\n`;
  if (!opts.keepAlive) head += "Connection: close\r\n";
  if (!opts.chunked) return Buffer.concat([Buffer.from(head + `Content-Length: ${body.length}\r\n\r\n`), body]);
  const parts = opts.chunks ?? [];
  if (!opts.chunks) for (let i = 0; i < body.length; i += 1000) parts.push(body.subarray(i, i + 1000));
  const framed = parts.flatMap((p) => [Buffer.from(`${p.length.toString(16)};ext=1\r\n`), p, Buffer.from("\r\n")]);
  const last = opts.open ? [] : [Buffer.from("0\r\nTrailer: x\r\n\r\n")];
  return Buffer.concat([Buffer.from(head + "Transfer-Encoding: chunked\r\n\r\n"), ...framed, ...last]);
}

/**
 * Sends requests on one connection, each once the one before is answered,
 * and returns each answer. A request the add-on answers before it has read
 * all of it ends the exchange: Node.js drops what came in on a connection
 * once a write to it fails, so a test of a refusal part way sends no more
 * than the add-on reads.
 */
export function exchange(socketPath: string, requests: Buffer[]): Promise<RawAnswer[]> {
  return new Promise((resolve, reject) => {
    const answers: RawAnswer[] = [];
    let pending = Buffer.alloc(0);
    let sent = 0;
    let settled = false;
    const sock = connect(socketPath);
    const finish = (err?: Error) => {
      if (settled) return;
      settled = true;
      sock.destroy();
      if (err && answers.length < requests.length) reject(err);
      else resolve(answers);
    };
    const sendNext = async () => {
      const raw = requests[sent++];
      if (!raw) return;
      const answered = answers.length;
      for (let i = 0; i < raw.length; i += 64 << 10) {
        await tick();
        if (answers.length !== answered || sock.destroyed) return;
        if (!sock.write(raw.subarray(i, i + (64 << 10)))) await new Promise((r) => sock.once("drain", r));
      }
    };
    sock.on("connect", () => void sendNext().catch(() => undefined));
    sock.on("data", (d: Buffer) => {
      pending = Buffer.concat([pending, d]);
      for (;;) {
        const end = pending.indexOf("\r\n\r\n");
        if (end < 0) return;
        const head = pending.subarray(0, end).toString("latin1");
        const length = Number(/\r\ncontent-length:\s*(\d+)/i.exec(head)?.[1] ?? 0);
        if (pending.length < end + 4 + length) return;
        answers.push({ status: Number(head.split(" ")[1]), body: pending.subarray(end + 4, end + 4 + length) });
        pending = pending.subarray(end + 4 + length);
        if (answers.length === requests.length) return finish();
        void sendNext().catch(() => undefined);
      }
    });
    sock.on("error", (e) => {
      // Writing on after the add-on closed the connection fails; the
      // answers it sent are what count.
      if ((e as NodeJS.ErrnoException).code === "EPIPE" || (e as NodeJS.ErrnoException).code === "ECONNRESET") return;
      finish(e);
    });
    sock.on("close", () => finish(new Error(`the add-on closed the connection after ${answers.length} answers`)));
    sock.setTimeout(10_000, () => finish(new Error("the add-on didn't answer in time")));
  });
}
