import { readFileSync } from "node:fs";
import { request } from "node:https";
import path from "node:path";
import type { TLSSocket } from "node:tls";
import type { Panel } from "./panel";

/** What the edge answered for a page of a site, and the certificate it showed. */
export interface Visit {
  status: number;
  body: string;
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
export function visit(panel: Panel, host: string, pathname = "/"): Promise<Visit> {
  const [address, port] = panel.edge.https.split(":");
  return new Promise((resolve, reject) => {
    const req = request(
      {
        host: address,
        port: Number(port),
        path: pathname,
        servername: host,
        headers: { host },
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
            names: (certificate.subjectaltname ?? "")
              .split(",")
              .map((n) => n.trim().replace(/^DNS:/, ""))
              .filter(Boolean),
            issuer: certificate.issuer?.CN ?? "",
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
