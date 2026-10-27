import { type ApiClient, ApiError, unwrap } from "@/lib/api/client";
import type { Upload } from "./api";

/*
 * An ISO image goes to the library in pieces of 8 MiB, so an upload that
 * was cut off carries on with the pieces the server doesn't have. The
 * browser remembers which upload a file went to, by its name, size and
 * time, so choosing the same file again carries on where it stopped.
 * Every call names whose library the image goes to, as the owner the API
 * takes: server, or account:<id>.
 */

export function startUpload(
  api: ApiClient,
  owner: string,
  file: Pick<File, "name" | "size">,
  sha256?: string,
  purpose: "iso" | "import" = "iso",
): Promise<Upload> {
  return unwrap(
    api.POST("/api/v1/vms/uploads", {
      params: { query: { owner } },
      body: {
        name: file.name,
        sizeBytes: file.size,
        ...(sha256 ? { sha256 } : {}),
        ...(purpose === "import" ? { for: "import" as const } : {}),
      },
    }),
  );
}

/**
 * Keeps a finished upload for import in its owner's imports directory, and
 * says where it went, for a machine's source.
 */
export async function keepUpload(api: ApiClient, owner: string, id: string): Promise<string> {
  const kept = await unwrap(
    api.POST("/api/v1/vms/uploads/{upload}/keep", {
      params: { path: { upload: id }, query: { owner } },
    }),
  );
  return kept.path;
}

/** What a disk image or backup uploaded for import may be called. */
export const importName =
  /^[A-Za-z0-9][A-Za-z0-9._+-]{0,110}\.(img|raw|qcow2|qcow|vmdk|vdi|vhdx|tar\.gz|tar\.xz|tar\.zst|tgz)$/;

/**
 * Uploads a disk image or backup to make machines from, carrying on with
 * an upload of the same file that was cut off, and answers where the server
 * keeps it.
 */
export async function uploadForImport(
  api: ApiClient,
  owner: string,
  file: File,
  options: SendOptions = {},
): Promise<string> {
  let upload: Upload | null = null;
  const before = rememberedUpload(file);
  if (before) {
    upload = await getUpload(api, owner, before).catch(() => null);
  }
  if (upload?.for !== "import") {
    upload = await startUpload(api, owner, file, undefined, "import");
    rememberUpload(file, upload.id);
  }
  const done = await sendFile(api, owner, upload, file, options);
  const kept = await keepUpload(api, owner, done.id);
  rememberUpload(file, undefined);
  return kept;
}

export function getUpload(api: ApiClient, owner: string, id: string): Promise<Upload> {
  return unwrap(
    api.GET("/api/v1/vms/uploads/{upload}", {
      params: { path: { upload: id }, query: { owner } },
    }),
  );
}

export function cancelUpload(api: ApiClient, owner: string, id: string): Promise<unknown> {
  return unwrap(
    api.DELETE("/api/v1/vms/uploads/{upload}", {
      params: { path: { upload: id }, query: { owner } },
    }),
  );
}

export function sendChunk(
  api: ApiClient,
  owner: string,
  id: string,
  index: number,
  data: Blob,
): Promise<Upload> {
  return unwrap(
    api.PUT("/api/v1/vms/uploads/{upload}/chunks/{index}", {
      params: { path: { upload: id, index }, query: { owner } },
      // The piece goes as it is, not as JSON.
      body: data as unknown as string,
      bodySerializer: (body: unknown) => body as BodyInit,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

/** The pieces of an upload the server doesn't have yet, in order. */
export function missingChunks(u: Pick<Upload, "chunks" | "received">): number[] {
  const have = new Set(u.received ?? []);
  const out: number[] = [];
  for (let i = 0; i < u.chunks; i++) {
    if (!have.has(i)) {
      out.push(i);
    }
  }
  return out;
}

/** Where piece i of an upload starts and ends in the file. */
export function chunkRange(
  u: Pick<Upload, "chunkBytes" | "sizeBytes">,
  i: number,
): [start: number, end: number] {
  const start = i * u.chunkBytes;
  return [start, Math.min(start + u.chunkBytes, u.sizeBytes)];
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

/** The longest an upload waits for the panel to take pieces again. */
const longestWait = 60_000;

/**
 * How long to wait before sending a piece the panel refused for coming
 * too often: what the refusal says, or a few seconds when it doesn't say;
 * undefined for any other refusal.
 */
export function retryWait(error: unknown): number | undefined {
  if (!(error instanceof ApiError) || error.status !== 429) {
    return undefined;
  }
  const seconds = Number(error.problem.params?.retryAfter);
  if (!Number.isFinite(seconds) || seconds < 0) {
    return 5_000;
  }
  return Math.min(seconds * 1000, longestWait);
}

function wait(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        reject(signal.reason ?? new DOMException("The upload was stopped.", "AbortError"));
      },
      { once: true },
    );
  });
}

/**
 * Sends the pieces of a file the server doesn't have yet, a few at once,
 * and resolves with the upload once every piece is there.
 */
export async function sendFile(
  api: ApiClient,
  owner: string,
  upload: Upload,
  file: Blob,
  { onProgress, signal, parallel = 3, sleep = wait }: SendOptions = {},
): Promise<Upload> {
  const queue = missingChunks(upload);
  const size = (i: number) => {
    const [start, end] = chunkRange(upload, i);
    return end - start;
  };
  let sent = upload.sizeBytes - queue.reduce((sum, i) => sum + size(i), 0);
  let last = upload;
  onProgress?.(sent, upload.sizeBytes);
  const worker = async () => {
    for (let i = queue.shift(); i !== undefined; i = queue.shift()) {
      if (signal?.aborted) {
        throw signal.reason ?? new DOMException("The upload was stopped.", "AbortError");
      }
      const [start, end] = chunkRange(upload, i);
      // A large image sent quickly can outrun the panel's limit on
      // requests; the piece goes again once the panel says it may.
      for (;;) {
        try {
          last = await sendChunk(api, owner, upload.id, i, file.slice(start, end));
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
  return last.complete ? last : getUpload(api, owner, upload.id);
}

const storageKey = "racksail.vms.uploads";

/** What the browser remembers a file by. */
export function fileKey(file: Pick<File, "name" | "size" | "lastModified">): string {
  return `${file.name}:${file.size}:${file.lastModified}`;
}

function remembered(): Record<string, string> {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(storageKey) ?? "{}");
    return value && typeof value === "object" ? (value as Record<string, string>) : {};
  } catch {
    return {};
  }
}

/** The upload a file went to before, if the browser remembers one. */
export function rememberedUpload(
  file: Pick<File, "name" | "size" | "lastModified">,
): string | undefined {
  return remembered()[fileKey(file)];
}

/** Remembers the upload a file goes to, or forgets it without one. */
export function rememberUpload(
  file: Pick<File, "name" | "size" | "lastModified">,
  id: string | undefined,
): void {
  const all = remembered();
  if (id) {
    all[fileKey(file)] = id;
  } else {
    delete all[fileKey(file)];
  }
  try {
    localStorage.setItem(storageKey, JSON.stringify(all));
  } catch {
    // Without storage, an upload that was cut off starts over.
  }
}
