import { createServer, type Server } from "node:http";

/** A request the receiver took. */
export interface Received {
  method: string;
  path: string;
  headers: Record<string, string | string[] | undefined>;
  body: string;
}

/** An HTTP receiver of webhooks, on a loopback port of its own. */
export interface Receiver {
  url: string;
  received: Received[];
  close: () => Promise<void>;
}

/**
 * Starts a receiver that answers every request with 204 and keeps it, as
 * a webhook's or a notification's receiver would.
 */
export async function receiver(): Promise<Receiver> {
  const received: Received[] = [];
  const server: Server = createServer(async (req, res) => {
    const parts: Buffer[] = [];
    for await (const part of req) {
      parts.push(part as Buffer);
    }
    received.push({
      method: req.method ?? "",
      path: new URL(req.url ?? "/", "http://receiver").pathname,
      headers: req.headers,
      body: Buffer.concat(parts).toString("utf8"),
    });
    res.writeHead(204).end();
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  const port = typeof address === "object" && address ? address.port : 0;
  return {
    url: `http://127.0.0.1:${port}`,
    received,
    close: () =>
      new Promise((resolve) => {
        server.closeAllConnections();
        server.close(() => resolve());
      }),
  };
}
