import { readFileSync } from "node:fs";
import { type IncomingHttpHeaders, request as plainRequest } from "node:http";
import { request } from "node:https";
import path from "node:path";
import type { TLSSocket } from "node:tls";
import type { Panel } from "./panel";

/** What the edge answered for a page of a site, and the certificate it showed. */
export interface Visit {
  status: number;
  body: string;
  headers: IncomingHttpHeaders;
  /** The names the certificate is for, from its subject alternative names. */
  names: string[];
  /** Who issued the certificate. */
  issuer: string;
}

/** The root of the local CA racksail dev's edge gets its certificates from. */
export function localCA(panel: Panel): Buffer {
  return readFileSync(path.join(panel.data, "state", "edge", "caddy", "pki", "authorities", "local", "root.crt"));
}

/**
 * Visits a site through the panel's edge over HTTPS, as a browser that
 * trusts the local CA would: the certificate must lead to the CA and be
 * for the name visited, or the visit fails.
 */
export function visit(panel: Panel, host: string, pathname = "/", headers: Record<string, string> = {}): Promise<Visit> {
  const [address, port] = panel.edge.https.split(":");
  return new Promise((resolve, reject) => {
    const req = request(
      {
        host: address,
        port: Number(port),
        path: pathname,
        servername: host,
        headers: { ...headers, host },
        ca: localCA(panel),
        agent: false,
        timeout: 10_000,
      },
      (res) => {
        const certificate = (res.socket as TLSSocket).getPeerCertificate();
        const chunks: Buffer[] = [];
        res.on("data", (chunk: Buffer) => chunks.push(chunk));
        res.on("end", () =>
          resolve({
            status: res.statusCode ?? 0,
            body: Buffer.concat(chunks).toString("utf8"),
            headers: res.headers,
            names: (certificate.subjectaltname ?? "")
              .split(",")
              .map((n) => n.trim().replace(/^DNS:/, ""))
              .filter(Boolean),
            // A name may hold more than one common name.
            issuer: [certificate.issuer?.CN ?? ""].flat().join(", "),
          }),
        );
        res.on("error", reject);
      },
    );
    req.on("timeout", () => req.destroy(new Error(`the edge didn't answer for ${host} within 10 seconds`)));
    req.on("error", reject);
    req.end();
  });
}

/** The page a site serves, or what went wrong getting it, for polling until it is right. */
export async function page(panel: Panel, host: string, pathname = "/"): Promise<string> {
  try {
    const answer = await visit(panel, host, pathname);
    return `${answer.status} ${answer.body}`;
  } catch (error) {
    return `failed: ${(error as Error).message}`;
  }
}

/** A step of following a link: where it went, and what answered. */
export interface Hop {
  url: string;
  status: number;
  /** Where a redirect sent it. */
  location?: string;
  /** What answered, the page itself for the last step. */
  body: string;
}

/** Asks the panel for one of its own pages at the address it listens on, whatever name the link gave it. */
function panelPage(panel: Panel, url: URL, headers: Record<string, string>): Promise<{ status: number; headers: IncomingHttpHeaders; body: string }> {
  const listens = new URL(panel.url);
  return new Promise((resolve, reject) => {
    const req = plainRequest(
      {
        host: "127.0.0.1",
        port: Number(listens.port),
        path: url.pathname + url.search,
        headers: { ...headers, host: url.host },
        agent: false,
      },
      (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (chunk: Buffer) => chunks.push(chunk));
        res.on("end", () => resolve({ status: res.statusCode ?? 0, headers: res.headers, body: Buffer.concat(chunks).toString("utf8") }));
        res.on("error", reject);
      },
    );
    req.on("error", reject);
    req.end();
  });
}

/**
 * Follows a link as a browser that trusts the local CA would, through the
 * edge for sites and to the panel for its own pages, keeping each name's
 * cookies, until something answers other than a redirect.
 */
export async function follow(panel: Panel, url: string): Promise<Hop[]> {
  const cookies = new Map<string, Map<string, string>>();
  const hops: Hop[] = [];
  let next = new URL(url);
  for (let i = 0; i < 10; i++) {
    const jar = cookies.get(next.hostname) ?? new Map<string, string>();
    cookies.set(next.hostname, jar);
    const cookie = [...jar].map(([name, value]) => `${name}=${value}`).join("; ");
    const headers: Record<string, string> = cookie ? { cookie } : {};
    const answer =
      next.protocol === "https:"
        ? await visit(panel, next.host, next.pathname + next.search, headers)
        : await panelPage(panel, next, headers);
    for (const set of answer.headers["set-cookie"] ?? []) {
      const [pair = ""] = set.split(";");
      const at = pair.indexOf("=");
      jar.set(pair.slice(0, at).trim(), pair.slice(at + 1).trim());
    }
    const location = answer.headers.location;
    hops.push({ url: next.href, status: answer.status, ...(location ? { location } : {}), body: answer.body });
    if (answer.status < 300 || answer.status >= 400 || !location) {
      return hops;
    }
    next = new URL(location, next);
  }
  throw new Error(`following ${url} went through more than ten redirects: ${JSON.stringify(hops)}`);
}
