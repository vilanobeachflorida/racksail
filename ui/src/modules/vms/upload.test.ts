import { describe, expect, it } from "vitest";
import { fileToSend } from "@/test/files";
import { fakeApi, json } from "@/test/render";
import type { Upload } from "./api";
import {
  chunkRange,
  fileKey,
  importName,
  missingChunks,
  rememberedUpload,
  rememberUpload,
  sendFile,
  startUpload,
  uploadForImport,
} from "./upload";
import { machineNameOf } from "./wizard/start";

const MiB = 1 << 20;

function upload(fields: Partial<Upload> = {}): Upload {
  return {
    id: "0123456789abcdef01234567",
    name: "debian.iso",
    sizeBytes: 20 * MiB,
    chunkBytes: 8 * MiB,
    chunks: 3,
    received: [],
    bytes: 0,
    complete: false,
    scope: { level: "server" },
    createdAt: "2026-10-19T12:00:00Z",
    ...fields,
  } as Upload;
}

describe("an upload", () => {
  it("knows which pieces are missing and where each one is", () => {
    expect(missingChunks(upload({ received: [1] }))).toEqual([0, 2]);
    expect(chunkRange(upload(), 0)).toEqual([0, 8 * MiB]);
    expect(chunkRange(upload(), 2)).toEqual([16 * MiB, 20 * MiB]);
  });

  it("starts for the owner's library", async () => {
    let asked = "";
    const api = fakeApi({
      "POST /api/v1/vms/uploads": async (request) => {
        asked = `${new URL(request.url).search} ${await request.text()}`;
        return json(upload());
      },
    });
    await startUpload(
      api,
      "account:acct_01",
      { name: "debian.iso", size: 20 * MiB },
      "ab".repeat(32),
    );
    expect(asked).toBe(
      `?owner=account%3Aacct_01 {"name":"debian.iso","sizeBytes":${20 * MiB},"sha256":"${"ab".repeat(32)}"}`,
    );
  });

  it("sends only the pieces the server doesn't have, and says how far it got", async () => {
    const sent: { index: string; size: number; type: string | null }[] = [];
    const received = new Set([1]);
    const api = fakeApi({
      "PUT /api/v1/vms/uploads/0123456789abcdef01234567/chunks/0": async (request) => {
        sent.push({
          index: "0",
          size: (await request.arrayBuffer()).byteLength,
          type: request.headers.get("Content-Type"),
        });
        received.add(0);
        return json(upload({ received: [...received], complete: received.size === 3 }));
      },
      "PUT /api/v1/vms/uploads/0123456789abcdef01234567/chunks/2": async (request) => {
        sent.push({
          index: "2",
          size: (await request.arrayBuffer()).byteLength,
          type: request.headers.get("Content-Type"),
        });
        received.add(2);
        return json(upload({ received: [...received], complete: received.size === 3 }));
      },
      "GET /api/v1/vms/uploads/0123456789abcdef01234567": () =>
        json(upload({ received: [0, 1, 2], complete: true })),
    });
    const progress: number[] = [];
    const done = await sendFile(
      api,
      "server",
      upload({ received: [1] }),
      fileToSend(new Uint8Array(20 * MiB)),
      { onProgress: (sent) => progress.push(sent), parallel: 1 },
    );
    expect(done.complete).toBe(true);
    expect(sent).toEqual([
      { index: "0", size: 8 * MiB, type: "application/octet-stream" },
      { index: "2", size: 4 * MiB, type: "application/octet-stream" },
    ]);
    expect(progress).toEqual([8 * MiB, 16 * MiB, 20 * MiB]);
  });

  it("waits when the panel says it comes too often, and carries on", async () => {
    let tries = 0;
    const api = fakeApi({
      "PUT /api/v1/vms/uploads/0123456789abcdef01234567/chunks/0": () => {
        tries++;
        if (tries === 1) {
          return json({ status: 429, code: "core.rate_limited", params: { retryAfter: 7 } }, 429);
        }
        return json(upload({ received: [0, 1, 2], complete: true }));
      },
    });
    const waits: number[] = [];
    const done = await sendFile(
      api,
      "server",
      upload({ received: [1, 2] }),
      fileToSend(new Uint8Array(20 * MiB)),
      {
        sleep: async (ms) => {
          waits.push(ms);
        },
      },
    );
    expect(done.complete).toBe(true);
    expect(tries).toBe(2);
    expect(waits).toEqual([7000]);
  });

  it("keeps a file for import in the owner's imports directory", async () => {
    const asked: string[] = [];
    const api = fakeApi({
      "POST /api/v1/vms/uploads": async (request) => {
        asked.push(await request.text());
        return json(upload({ for: "import", name: "web1.tar.gz", sizeBytes: 3, chunks: 1 }));
      },
      "PUT /api/v1/vms/uploads/0123456789abcdef01234567/chunks/0": () =>
        json(upload({ for: "import", received: [0], complete: true, sizeBytes: 3, chunks: 1 })),
      "POST /api/v1/vms/uploads/0123456789abcdef01234567/keep": () =>
        json({ path: "/srv/racksail/vms/imports/acct_01/web1.tar.gz", sizeBytes: 3 }),
    });
    const file = fileToSend(new Uint8Array(3), "web1.tar.gz", { lastModified: 2 });
    const path = await uploadForImport(api, "account:acct_01", file);
    expect(path).toBe("/srv/racksail/vms/imports/acct_01/web1.tar.gz");
    expect(JSON.parse(asked[0] ?? "{}")).toMatchObject({ name: "web1.tar.gz", for: "import" });
    expect(rememberedUpload(file)).toBeUndefined();
    expect(importName.test("web1.tar.gz")).toBe(true);
    expect(importName.test("../web1.tar.gz")).toBe(false);
    expect(machineNameOf("Web Server 1.tar.gz")).toBe("web-server-1");
    expect(machineNameOf("2024-backup.tgz")).toBe("backup");
  });

  it("stops when it is asked to", async () => {
    const api = fakeApi();
    const stop = new AbortController();
    stop.abort(new DOMException("stopped", "AbortError"));
    await expect(
      sendFile(api, "server", upload(), fileToSend(new Uint8Array(20 * MiB)), {
        signal: stop.signal,
      }),
    ).rejects.toThrow("stopped");
  });

  it("is remembered by the file it sends, until it is done", () => {
    const file = { name: "debian.iso", size: 20 * MiB, lastModified: 1 } as File;
    expect(fileKey(file)).toBe(`debian.iso:${20 * MiB}:1`);
    expect(rememberedUpload(file)).toBeUndefined();
    rememberUpload(file, "0123456789abcdef01234567");
    expect(rememberedUpload(file)).toBe("0123456789abcdef01234567");
    rememberUpload(file, undefined);
    expect(rememberedUpload(file)).toBeUndefined();
  });
});
