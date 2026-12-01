import { type ChildProcess, spawn } from "node:child_process";
import { closeSync, existsSync, mkdirSync, openSync, readFileSync } from "node:fs";
import { createServer } from "node:net";
import path from "node:path";
import { test as base, expect } from "@playwright/test";
// Named with their extensions, as Node's own test runner loads this file
// for the harness's tests.
import { serveCatalog } from "./catalog.ts";
import { turnOn } from "./flows.ts";
import { type Receiver, receiver } from "./receiver.ts";

/**
 * A racksail dev of a journey's own, started afresh for it, so a journey
 * finds the server as a new install leaves it and changes nothing another
 * journey sees.
 */
export interface Panel {
  /** Where the panel answers, such as http://127.0.0.1:7370. */
  url: string;
  /** The data directory, which holds the setup code of a panel that signs people in. */
  data: string;
  /** Where the edge serves HTTP and HTTPS once a module adds a route. */
  edge: { http: string; https: string };
  /** The panel's log so far. */
  log: () => string;
}

/** The journeys' catalog, served to the panel and trusted by it. */
export interface Catalog {
  /** The catalog's ID in the panel. */
  id: string;
  /** Where it is served. */
  url: string;
}

export interface PanelOptions {
  /** Starts the panel with --sign-in, which asks people to sign in as a server does. */
  signIn: boolean;
}

/** The repository's root. */
export const repo = path.resolve(import.meta.dirname, "../../..");

/** The binary the journeys run, which make e2e-journeys builds with the UI. */
export function binary(env: NodeJS.ProcessEnv = process.env): string {
  return path.resolve(repo, env.RACKSAIL_E2E_BINARY ?? "bin/racksail");
}

/**
 * The address of the panel a worker starts: the first port, 7370 unless
 * RACKSAIL_E2E_JOURNEY_PORT says otherwise, plus the worker's index, so
 * workers running side by side never share one.
 */
export function panelAddress(parallelIndex: number, env: NodeJS.ProcessEnv = process.env): string {
  const first = Number(env.RACKSAIL_E2E_JOURNEY_PORT ?? 7370);
  if (!Number.isInteger(first) || first <= 0 || first + parallelIndex > 65535) {
    throw new Error(`RACKSAIL_E2E_JOURNEY_PORT isn't a port: ${env.RACKSAIL_E2E_JOURNEY_PORT}`);
  }
  return `127.0.0.1:${first + parallelIndex}`;
}

/** The arguments racksail dev starts with for a journey. */
export function panelArguments(options: {
  addr: string;
  data: string;
  edgeHTTP: string;
  edgeHTTPS: string;
  signIn: boolean;
  downloads?: string;
}): string[] {
  return [
    "dev",
    "--fresh",
    "--addr",
    options.addr,
    "--edge-http",
    options.edgeHTTP,
    "--edge-https",
    options.edgeHTTPS,
    "--data",
    options.data,
    ...(options.signIn ? ["--sign-in"] : []),
    ...(options.downloads ? ["--downloads", options.downloads] : []),
  ];
}

/**
 * Refuses an address something listens on already, such as a panel left
 * running: the journey would check that panel rather than its own.
 */
async function vacant(addr: string): Promise<void> {
  const [host, port] = addr.split(":");
  await new Promise<void>((resolve, reject) => {
    const server = createServer();
    server.once("error", (error: NodeJS.ErrnoException) =>
      reject(
        error.code === "EADDRINUSE"
          ? new Error(`something listens on ${addr} already; stop it, or give RACKSAIL_E2E_JOURNEY_PORT another port`)
          : error,
      ),
    );
    server.listen(Number(port), host, () => server.close(() => resolve()));
  });
}

/** A loopback port nothing listens on right now, for the edge. */
async function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const server = createServer();
    server.unref();
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      const port = typeof address === "object" && address ? address.port : 0;
      server.close(() => resolve(port));
    });
  });
}

/** The last lines of a log, for saying why a panel didn't start. */
function tail(file: string, lines = 30): string {
  try {
    return readFileSync(file, "utf8").trimEnd().split("\n").slice(-lines).join("\n");
  } catch {
    return "";
  }
}

/** Waits for the panel to answer its health check, or says why it never will. */
async function ready(url: string, child: ChildProcess, log: string): Promise<void> {
  const deadline = Date.now() + 60_000;
  while (Date.now() < deadline) {
    if (child.exitCode !== null || child.signalCode !== null) {
      throw new Error(`racksail dev stopped (${child.exitCode ?? child.signalCode}):\n${tail(log)}`);
    }
    try {
      const answer = await fetch(`${url}/api/v1/health`);
      if (answer.ok) {
        return;
      }
    } catch {
      // Not listening yet.
    }
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
  throw new Error(`racksail dev didn't answer at ${url} within a minute:\n${tail(log)}`);
}

/** Stops the panel, giving it ten seconds to finish what it's doing. */
async function stop(child: ChildProcess): Promise<void> {
  if (child.exitCode !== null || child.signalCode !== null) {
    return;
  }
  const exited = new Promise<void>((resolve) => child.once("exit", () => resolve()));
  child.kill("SIGTERM");
  const timer = setTimeout(() => child.kill("SIGKILL"), 10_000);
  await exited;
  clearTimeout(timer);
}

export const test = base.extend<PanelOptions & { panel: Panel; catalog: Catalog; hooks: Receiver }>({
  // A receiver for the webhooks and notifications a journey sends.
  hooks: async ({}, use) => {
    const hooks = await receiver();
    try {
      await use(hooks);
    } finally {
      await hooks.close();
    }
  },
  signIn: [false, { option: true }],
  panel: [
    async ({ signIn }, use, info) => {
      const program = binary();
      if (!existsSync(program)) {
        throw new Error(`${program} isn't built; make e2e-journeys builds it with the UI`);
      }
      const addr = panelAddress(info.parallelIndex);
      await vacant(addr);
      const data = path.join(repo, `.dev-e2e-journey-${info.parallelIndex}`);
      mkdirSync(data, { recursive: true });
      const edge = { http: `127.0.0.1:${await freePort()}`, https: `127.0.0.1:${await freePort()}` };
      const log = info.outputPath("racksail-dev.log");
      mkdirSync(path.dirname(log), { recursive: true });
      const out = openSync(log, "w");
      const child = spawn(
        program,
        panelArguments({
          addr,
          data,
          edgeHTTP: edge.http,
          edgeHTTPS: edge.https,
          signIn,
          downloads: process.env.RACKSAIL_E2E_JOURNEY_DOWNLOADS,
        }),
        { cwd: repo, stdio: ["ignore", out, out] },
      );
      closeSync(out);
      // Passkeys are bound to the name the panel was opened at, and
      // localhost is one; 127.0.0.1 isn't.
      const url = `http://${signIn ? addr.replace("127.0.0.1", "localhost") : addr}`;
      try {
        await ready(`http://${addr}`, child, log);
        await use({ url, data, edge, log: () => readFileSync(log, "utf8") });
      } finally {
        await stop(child);
        if (info.status !== info.expectedStatus) {
          await info.attach("racksail-dev.log", { path: log, contentType: "text/plain" });
        }
      }
    },
    { timeout: 90_000 },
  ],
  baseURL: async ({ panel }, use) => {
    await use(panel.url);
  },
  // The marketplace trusts the journeys' catalog as anyone adds one of
  // their own: its address and the key its index is signed with.
  catalog: async ({ request }, use) => {
    const dir = process.env.RACKSAIL_E2E_JOURNEY_CATALOG;
    const key = process.env.RACKSAIL_E2E_JOURNEY_CATALOG_KEY;
    if (!dir || !key) {
      throw new Error("the journeys' catalog isn't published; journeys.config.ts publishes it before the run");
    }
    const served = await serveCatalog(dir);
    try {
      await turnOn(request, "marketplace");
      const added = await request.post("/api/v1/core/catalogs", {
        data: { scope: { level: "server" }, spec: { name: "journeys", title: "Journeys", url: served.url, keys: [key] } },
      });
      expect(added.status(), await added.text()).toBe(202);
      const id: string = (await added.json()).changes[0].id;
      await expect
        .poll(
          async () => {
            const answer = await request.get(`/api/v1/core/catalogs/${id}`);
            return answer.ok() ? (((await answer.json()) as { status?: { items?: number } }).status?.items ?? 0) : 0;
          },
          { timeout: 60_000, message: "the panel fetches the journeys' catalog" },
        )
        .toBeGreaterThan(0);
      await use({ id, url: served.url });
    } finally {
      await served.close();
    }
  },
});

export { expect };
