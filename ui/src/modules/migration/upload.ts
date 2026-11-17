import { type ApiClient, ApiError, type Schemas, unwrap } from "@/lib/api/client";

/*
 * The archive a migration's source is read from goes up to the migration
 * in pieces of 8 MiB once the migration is made, so an upload that was cut
 * off carries on with the pieces the server doesn't have: choosing the same
 * file again on the migration's screen sends only those. The file chosen
 * on the screen that makes the migration waits here for the migration's
 * screen to send it, since the page goes there once the migration is made.
 */

export type UploadState = Schemas["MigrationUploadState"];

/** The most an archive uploaded to a migration may have, as the server takes it. */
export const maxArchiveBytes = 2 ** 40;

/** The files an archive is chosen among, by how they are packed. */
export const archiveTypes = ".tar,.tar.gz,.tgz,.tar.zst,.tzst,.zip";

const archiveEnding = /\.(tar|tar\.gz|tgz|tar\.zst|tzst|zip)$/i;

/**
 * The name an archive goes by: the file's, with what a name on the server
 * can't have replaced, or undefined for a file the migration can't read,
 * since only the name says how it is packed.
 */
export function archiveName(file: string): string | undefined {
  const ending = archiveEnding.exec(file)?.[0];
  if (!ending) {
    return undefined;
  }
  const stem =
    file
      .slice(0, -ending.length)
      .replace(/[^A-Za-z0-9._ ()+-]/g, "-")
      .replace(/^[^A-Za-z0-9]+/, "") || "archive";
  return stem.slice(0, 255 - ending.length) + ending;
}

/** Whether a file can be the archive a migration's source is read from. */
export function isArchive(file: Pick<File, "name" | "size">): boolean {
  return archiveName(file.name) !== undefined && file.size > 0 && file.size <= maxArchiveBytes;
}

/** How many pieces an archive goes up in. */
export function partsOf(u: Pick<UploadState, "sizeBytes" | "chunkBytes">): number {
  return Math.ceil(u.sizeBytes / u.chunkBytes);
}

/** The pieces of an archive the server doesn't have yet, in order. */
export function missingParts(u: Pick<UploadState, "sizeBytes" | "chunkBytes" | "parts">): number[] {
  const have = new Set(u.parts ?? []);
  const out: number[] = [];
  for (let i = 0; i < partsOf(u); i++) {
    if (!have.has(i)) {
      out.push(i);
    }
  }
  return out;
}

/** Where piece i of an archive starts and ends in the file. */
export function partRange(
  u: Pick<UploadState, "sizeBytes" | "chunkBytes">,
  i: number,
): [start: number, end: number] {
  const start = i * u.chunkBytes;
  return [start, Math.min(start + u.chunkBytes, u.sizeBytes)];
}

/** Which pieces of a migration's archive are there. */
export function getArchiveUpload(api: ApiClient, id: string): Promise<UploadState> {
  return unwrap(api.GET("/api/v1/migration/migrations/{id}/upload", { params: { path: { id } } }));
}

/** Sends piece i of a migration's archive. */
export function sendArchivePart(
  api: ApiClient,
  id: string,
  index: number,
  data: Blob,
): Promise<UploadState> {
  return unwrap(
    api.PUT("/api/v1/migration/migrations/{id}/upload/chunks/{index}", {
      params: { path: { id, index } },
      // The piece goes as it is, not as JSON.
      body: data as unknown as string,
      bodySerializer: (body: unknown) => body as BodyInit,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

export interface SendOptions {
  /** Called as pieces arrive, with the bytes the server has. */
  onProgress?: (sent: number, total: number) => void;
  signal?: AbortSignal;
  /** How many pieces go at once. */
  parallel?: number;
  /** Waits before a piece the panel refused for coming too often goes again. */
  sleep?: (ms: number, signal?: AbortSignal) => Promise<void>;
}

/**
 * How long to wait before sending a piece the panel refused for coming
 * too often: what the refusal says, up to a minute, or a few seconds when
 * it doesn't say; undefined for any other refusal.
 */
export function retryWait(error: unknown): number | undefined {
  if (!(error instanceof ApiError) || error.status !== 429) {
    return undefined;
  }
  const seconds = Number(error.problem.params?.retryAfter);
  if (!Number.isFinite(seconds) || seconds < 0) {
    return 5_000;
  }
  return Math.min(seconds * 1000, 60_000);
}

function stopped(signal?: AbortSignal): unknown {
  return signal?.reason ?? new DOMException("The upload was stopped.", "AbortError");
}

function wait(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(stopped(signal));
      },
      { once: true },
    );
  });
}

/**
 * Sends the pieces of an archive the server doesn't have yet, a few at
 * once, and resolves with the upload once every piece is there.
 */
export async function sendArchive(
  api: ApiClient,
  id: string,
  upload: UploadState,
  file: Blob,
  { onProgress, signal, parallel = 3, sleep = wait }: SendOptions = {},
): Promise<UploadState> {
  const queue = missingParts(upload);
  const size = (i: number) => {
    const [start, end] = partRange(upload, i);
    return end - start;
  };
  let sent = upload.sizeBytes - queue.reduce((sum, i) => sum + size(i), 0);
  let last = upload;
  onProgress?.(sent, upload.sizeBytes);
  const worker = async () => {
    for (let i = queue.shift(); i !== undefined; i = queue.shift()) {
      if (signal?.aborted) {
        throw stopped(signal);
      }
      const [start, end] = partRange(upload, i);
      // A large archive sent quickly can outrun the panel's limit on
      // requests; the piece goes again once the panel says it may.
      for (;;) {
        try {
          last = await sendArchivePart(api, id, i, file.slice(start, end));
          break;
        } catch (err) {
          const ms = retryWait(err);
          if (ms === undefined) {
            throw err;
          }
          await sleep(ms, signal);
        }
      }
      sent += end - start;
      onProgress?.(sent, upload.sizeBytes);
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, parallel) }, worker));
  return last.complete ? last : getArchiveUpload(api, id);
}

const chosen = new Map<string, File>();

/** Keeps the archive chosen for a migration just made, for its screen to send. */
export function keepArchive(id: string, file: File): void {
  chosen.set(id, file);
}

/** The archive chosen for a migration on the screen that made it, while the page has it. */
export function keptArchive(id: string): File | undefined {
  return chosen.get(id);
}

/** Forgets the archive chosen for a migration, once it is all there. */
export function forgetArchive(id: string): void {
  chosen.delete(id);
}
