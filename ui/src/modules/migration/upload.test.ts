import { describe, expect, it } from "vitest";
import { fileToSend } from "@/test/files";
import { fakeApi, json } from "@/test/render";
import {
  archiveName,
  forgetArchive,
  isArchive,
  keepArchive,
  keptArchive,
  missingParts,
  partRange,
  sendArchive,
  type UploadState,
} from "./upload";

const MiB = 1 << 20;
const id = "mig_01k00000000000000000000009";
const chunks = `/api/v1/migration/migrations/${id}/upload/chunks`;

function state(fields: Partial<UploadState> = {}): UploadState {
  return { sizeBytes: 20 * MiB, chunkBytes: 8 * MiB, bytes: 0, parts: [], ...fields };
}

describe("an archive's name", () => {
  it("says how it is packed, with what a name on the server can't have replaced", () => {
    expect(archiveName("backup-acme.tar.gz")).toBe("backup-acme.tar.gz");
    expect(archiveName("Full Backup (2).TAR.ZST")).toBe("Full Backup (2).TAR.ZST");
    expect(archiveName("sauvegarde-été.zip")).toBe("sauvegarde--t-.zip");
    expect(archiveName("._hidden.tgz")).toBe("hidden.tgz");
    expect(archiveName("#.tar")).toBe("archive.tar");
    expect(archiveName(`${"a".repeat(300)}.tar.gz`)).toHaveLength(255);
    expect(archiveName("notes.txt")).toBeUndefined();
    expect(archiveName("backup.tar.gz.part")).toBeUndefined();
  });

  it("and its size say whether a file can be the archive", () => {
    expect(isArchive({ name: "b.tar", size: 1 })).toBe(true);
    expect(isArchive({ name: "b.tar", size: 0 })).toBe(false);
    expect(isArchive({ name: "b.tar", size: 2 ** 40 + 1 })).toBe(false);
    expect(isArchive({ name: "b.rar", size: 10 })).toBe(false);
  });
});

describe("an archive's upload", () => {
  it("knows which pieces are missing and where each one is", () => {
    expect(missingParts(state({ parts: [1] }))).toEqual([0, 2]);
    expect(missingParts(state({ sizeBytes: 8 * MiB }))).toEqual([0]);
    expect(partRange(state(), 0)).toEqual([0, 8 * MiB]);
    expect(partRange(state(), 2)).toEqual([16 * MiB, 20 * MiB]);
  });

  it("sends only the pieces the server doesn't have, as they are, and says how far it got", async () => {
    const sent: { index: string; size: number; type: string | null }[] = [];
    const parts = new Set([1]);
    const piece = (index: number) => async (request: Request) => {
      sent.push({
        index: String(index),
        size: (await request.arrayBuffer()).byteLength,
        type: request.headers.get("Content-Type"),
      });
      parts.add(index);
      return json(state({ parts: [...parts], complete: parts.size === 3 }));
    };
    const api = fakeApi({
      [`PUT ${chunks}/0`]: piece(0),
      [`PUT ${chunks}/2`]: piece(2),
    });
    const progress: number[] = [];
    const done = await sendArchive(
      api,
      id,
      state({ parts: [1] }),
      fileToSend(new Uint8Array(20 * MiB)),
      { onProgress: (n) => progress.push(n), parallel: 1 },
    );
    expect(done.complete).toBe(true);
    expect(sent).toEqual([
      { index: "0", size: 8 * MiB, type: "application/octet-stream" },
      { index: "2", size: 4 * MiB, type: "application/octet-stream" },
    ]);
    expect(progress).toEqual([8 * MiB, 16 * MiB, 20 * MiB]);
  });

  it("waits when the panel says pieces come too often, and carries on", async () => {
    let tries = 0;
    const api = fakeApi({
      [`PUT ${chunks}/2`]: () => {
        tries++;
        if (tries === 1) {
          return json({ status: 429, code: "core.rate_limited", params: { retryAfter: 3 } }, 429);
        }
        return json(state({ parts: [0, 1, 2], complete: true }));
      },
    });
    const waits: number[] = [];
    const done = await sendArchive(
      api,
      id,
      state({ parts: [0, 1] }),
      fileToSend(new Uint8Array(20 * MiB)),
      {
        sleep: async (ms) => {
          waits.push(ms);
        },
      },
    );
    expect(done.complete).toBe(true);
    expect(waits).toEqual([3000]);
  });

  it("asks what is there when the last piece's answer doesn't say it is all there", async () => {
    const api = fakeApi({
      [`PUT ${chunks}/0`]: () => json(state({ sizeBytes: 3, parts: [0] })),
      [`GET /api/v1/migration/migrations/${id}/upload`]: () =>
        json(state({ sizeBytes: 3, parts: [0], bytes: 3, complete: true, sha256: "ab" })),
    });
    const done = await sendArchive(api, id, state({ sizeBytes: 3 }), fileToSend("abc"));
    expect(done.sha256).toBe("ab");
  });

  it("stops between pieces once it is told to", async () => {
    const controller = new AbortController();
    const api = fakeApi({
      [`PUT ${chunks}/0`]: () => {
        controller.abort();
        return json(state({ parts: [0] }));
      },
    });
    await expect(
      sendArchive(api, id, state(), fileToSend(new Uint8Array(20 * MiB)), {
        signal: controller.signal,
        parallel: 1,
      }),
    ).rejects.toThrow();
  });

  it("keeps the file chosen for a migration just made until it is all there", () => {
    const file = new File(["abc"], "b.tar");
    keepArchive(id, file);
    expect(keptArchive(id)).toBe(file);
    forgetArchive(id);
    expect(keptArchive(id)).toBeUndefined();
  });
});
