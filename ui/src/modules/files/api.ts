import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

export type Entry = Schemas["FilesEntry"];
export type Listing = Schemas["FilesListing"];
export type FileText = Schemas["FilesFileText"];
export type SearchResult = Schemas["FilesSearchResult"];
export type Match = Schemas["FilesMatch"];
export type Version = Schemas["FilesVersion"];
export type Diff = Schemas["FilesDiff"];
export type DiffHunk = Schemas["FilesDiffHunk"];
export type TrashItem = Schemas["FilesTrashItem"];
export type TrashListing = Schemas["FilesTrashListing"];
export type Upload = Schemas["FilesUpload"];
export type TerminalTicket = Schemas["FilesTerminalTicket"];
export type TerminalSession = Schemas["FilesTerminalSession"];
export type KeyInfo = Schemas["FilesKeyInfo"];
export type SFTPUserSpec = Schemas["FilesSFTPUserSpec"];
export type SFTPUserStatus = Schemas["FilesSFTPUserStatus"];
export type ShellSpec = Schemas["FilesShellSpec"];
export type ShellStatus = Schemas["FilesShellStatus"];
export type SSHKey = Schemas["FilesSSHKey"];
export type Account = Schemas["CoreAccount"];

export { kindNames, paths } from "./paths";

/** The module's queries all start with this key. */
export const filesKey = ["files"] as const;

/** The accounts whose files the person may see. */
export function useAccounts() {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "accounts"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/core/accounts", { params: { query: { limit: 1000 } } })))
        .items ?? [],
  });
}

/** A folder's entries. */
export function useListing(account: string, path: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "listing", account, path],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/files/accounts/{account}/entries", {
          params: { path: { account }, query: { path } },
        }),
      ),
    enabled: account !== "",
  });
}

/** What an account's trash holds. */
export function useTrash(account: string, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "trash", account],
    queryFn: () =>
      unwrap(api.GET("/api/v1/files/accounts/{account}/trash", { params: { path: { account } } })),
    enabled: enabled && account !== "",
  });
}

/** A file as the editor opens it, now or as a snapshot has it. */
export function useText(account: string, path: string, version = "") {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "text", account, path, version],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/files/accounts/{account}/content", {
          params: { path: { account }, query: { path, ...(version ? { version } : {}) } },
        }),
      ),
    enabled: account !== "" && path !== "",
  });
}

/** The snapshots that hold a file. */
export function useVersions(account: string, path: string, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "versions", account, path],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/files/accounts/{account}/versions", {
            params: { path: { account }, query: { path } },
          }),
        )
      ).versions ?? [],
    enabled: enabled && account !== "" && path !== "",
  });
}

/** A file compared with a snapshot: the latest, or the one named. */
export function useDiff(account: string, path: string, version: string, enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "diff", account, path, version],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/files/accounts/{account}/diff", {
          params: { path: { account }, query: { path, ...(version ? { version } : {}) } },
        }),
      ),
    enabled: enabled && account !== "" && path !== "",
  });
}

/** What a search finds. */
export function useSearch(account: string, path: string, name: string, text: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "search", account, path, name, text],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/files/accounts/{account}/search", {
          params: {
            path: { account },
            query: { path, ...(name ? { name } : {}), ...(text ? { text } : {}) },
          },
        }),
      ),
    enabled: account !== "" && (name !== "" || text !== ""),
  });
}

/** The SSH keys that sign in to an account. */
export function useKeys(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "keys", account],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/files/accounts/{account}/ssh-keys", { params: { path: { account } } }),
        )
      ).keys ?? [],
    enabled: account !== "",
  });
}

/** The terminal log, of an account's shells or of everything. */
export function useSessions(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "sessions", account],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/files/terminal-sessions", {
            params: { query: account ? { account } : {} },
          }),
        )
      ).sessions ?? [],
  });
}

/** Refreshes what the module's screens show of an account's files. */
export function useRefreshFiles(): (account: string) => Promise<void> {
  const client = useQueryClient();
  return async (account: string) => {
    await Promise.all(
      ["listing", "trash", "text", "search", "versions", "diff"].map((what) =>
        client.invalidateQueries({ queryKey: [...filesKey, what, account] }),
      ),
    );
  };
}

/** The query and header that make a call a dry run, or happen once. */
function keyed(options: ChangeOptions) {
  return {
    ...(options.dryRun ? { query: { dryRun: true } } : {}),
    ...(options.idempotencyKey ? { header: { "Idempotency-Key": options.idempotencyKey } } : {}),
  };
}

/** A key that makes a call happen once, whatever retries it. */
export function onceKey(): string {
  return crypto.randomUUID();
}

export async function saveText(
  api: ApiClient,
  account: string,
  body: { path: string; content: string; expect?: string; create?: boolean },
): Promise<Entry> {
  return unwrap(
    api.PUT("/api/v1/files/accounts/{account}/content", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body,
    }),
  );
}

export async function makeFolder(api: ApiClient, account: string, path: string): Promise<Entry> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/folders", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body: { path },
    }),
  );
}

export async function renameEntry(
  api: ApiClient,
  account: string,
  path: string,
  name: string,
): Promise<Entry> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/rename", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body: { path, name },
    }),
  );
}

export async function moveEntries(
  api: ApiClient,
  account: string,
  paths: string[],
  to: string,
): Promise<Entry[]> {
  return (
    (
      await unwrap(
        api.POST("/api/v1/files/accounts/{account}/move", {
          params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
          body: { paths, to },
        }),
      )
    ).entries ?? []
  );
}

export async function copyEntries(
  api: ApiClient,
  account: string,
  paths: string[],
  to: string,
): Promise<Entry[]> {
  return (
    (
      await unwrap(
        api.POST("/api/v1/files/accounts/{account}/copy", {
          params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
          body: { paths, to },
        }),
      )
    ).entries ?? []
  );
}

export async function changePermissions(
  api: ApiClient,
  account: string,
  body: { paths: string[]; mode: number; recursive?: boolean; fileMode?: number; dirMode?: number },
): Promise<Schemas["FilesChmodResult"]> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/permissions", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body,
    }),
  );
}

export async function compress(
  api: ApiClient,
  account: string,
  body: { dir: string; names: string[]; dest: string; format: "zip" | "tar.gz" },
): Promise<Schemas["FilesArchiveResult"]> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/compress", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body,
    }),
  );
}

export async function extract(
  api: ApiClient,
  account: string,
  body: { archive: string; dest: string; merge?: boolean },
): Promise<Schemas["FilesArchiveResult"]> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/extract", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body,
    }),
  );
}

export async function trash(api: ApiClient, account: string, paths: string[]) {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/trash", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body: { paths },
    }),
  );
}

export async function restore(
  api: ApiClient,
  account: string,
  item: string,
  to = "",
): Promise<Entry> {
  return unwrap(
    api.POST("/api/v1/files/accounts/{account}/trash/{item}/restore", {
      params: { path: { account, item }, ...keyed({ idempotencyKey: onceKey() }) },
      body: to ? { to } : {},
    }),
  );
}

export async function deleteForGood(api: ApiClient, account: string, item: string) {
  return unwrap(
    api.DELETE("/api/v1/files/accounts/{account}/trash/{item}", {
      params: { path: { account, item }, ...keyed({ idempotencyKey: onceKey() }) },
    }),
  );
}

export async function emptyTrash(api: ApiClient, account: string) {
  return unwrap(
    api.DELETE("/api/v1/files/accounts/{account}/trash", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
    }),
  );
}

/** Where a file downloads from, or shows from for a preview. */
export function downloadUrl(account: string, path: string, inline = false, version = ""): string {
  const query = new URLSearchParams({ path });
  if (inline) {
    query.set("inline", "true");
  }
  if (version) {
    query.set("version", version);
  }
  return `/api/v1/files/accounts/${encodeURIComponent(account)}/download?${query.toString()}`;
}

/** What uploading reports as it goes: bytes the server has of the file. */
export type UploadProgress = (sent: number, total: number) => void;

/**
 * Uploads a file in pieces, sending a piece that fails up to twice more
 * before giving up, and puts it in place. An upload that fails is removed
 * from the server rather than left for its daily cleanup.
 */
export async function uploadFile(
  api: ApiClient,
  account: string,
  path: string,
  file: Blob,
  replace: boolean,
  progress?: UploadProgress,
): Promise<Entry> {
  const started = await unwrap(
    api.POST("/api/v1/files/accounts/{account}/uploads", {
      params: { path: { account }, ...keyed({ idempotencyKey: onceKey() }) },
      body: { path, size: file.size, replace },
    }),
  );
  const upload = { account, upload: started.id };
  try {
    const pieceBytes = started.pieceBytes;
    const received = new Set(started.received ?? []);
    let sent = 0;
    for (let index = 0; index < started.pieces; index++) {
      const piece = file.slice(index * pieceBytes, Math.min(file.size, (index + 1) * pieceBytes));
      if (!received.has(index)) {
        const body = new Uint8Array(await piece.arrayBuffer());
        for (let tries = 0; ; tries++) {
          const res = await api.PUT(
            "/api/v1/files/accounts/{account}/uploads/{upload}/pieces/{index}",
            {
              params: { path: { ...upload, index } },
              body: body as unknown as string,
              bodySerializer: (b: unknown) => b as BodyInit,
              headers: { "Content-Type": "application/octet-stream" },
            },
          );
          if (!res.error || tries >= 2) {
            await unwrap(Promise.resolve(res));
            break;
          }
        }
      }
      sent += piece.size;
      progress?.(sent, file.size);
    }
    return await unwrap(
      api.POST("/api/v1/files/accounts/{account}/uploads/{upload}/finish", {
        params: { path: upload, ...keyed({ idempotencyKey: onceKey() }) },
      }),
    );
  } catch (error) {
    // What went wrong is the error to report, whatever removing it does.
    await api
      .DELETE("/api/v1/files/accounts/{account}/uploads/{upload}", { params: { path: upload } })
      .catch(() => undefined);
    throw error;
  }
}

/** Asks for a terminal with an account's shell. */
export async function openShell(
  api: ApiClient,
  account: string,
  dir: string,
  cols: number,
  rows: number,
): Promise<TerminalTicket> {
  return unwrap(
    api.POST("/api/v1/files/terminals", {
      body: { account, ...(dir ? { dir } : {}), cols, rows },
    }),
  );
}

/** Asks for a terminal at the server's sign-in prompt. */
export async function openRoot(
  api: ApiClient,
  cols: number,
  rows: number,
): Promise<TerminalTicket> {
  return unwrap(api.POST("/api/v1/files/terminals/root", { body: { cols, rows } }));
}

/** What a root terminal showed. */
export async function transcript(api: ApiClient, session: string) {
  return unwrap(
    api.GET("/api/v1/files/terminal-sessions/{session}/transcript", {
      params: { path: { session } },
    }),
  );
}

/** Joins a folder and a name within an account's files. */
export function join(dir: string, name: string): string {
  return dir ? `${dir}/${name}` : name;
}

/** The folder a path is in, "" for the account's top. */
export function parentOf(path: string): string {
  const i = path.lastIndexOf("/");
  return i < 0 ? "" : path.slice(0, i);
}

/** A path's last part. */
export function baseName(path: string): string {
  const i = path.lastIndexOf("/");
  return i < 0 ? path : path.slice(i + 1);
}

/** Permission bits as the octal digits people write, such as 644. */
export function octal(mode: number): string {
  return (mode & 0o777).toString(8).padStart(3, "0");
}

/** Permission bits as ls writes them, such as rw-r--r--. */
export function symbolic(mode: number): string {
  const bits = ["r", "w", "x"];
  let out = "";
  for (let shift = 6; shift >= 0; shift -= 3) {
    for (let i = 0; i < 3; i++) {
      out += mode & (1 << (shift + 2 - i)) ? bits[i] : "-";
    }
  }
  return out;
}

/** Whether a name looks like an archive the file manager extracts. */
export function isArchive(name: string): boolean {
  return /\.(zip|tar|tar\.gz|tgz|tar\.zst|tzst)$/i.test(name);
}

/** How a file previews: as an image, a video, audio, a PDF, text, or not at all. */
export function previewKind(name: string): "image" | "video" | "audio" | "pdf" | "text" | "none" {
  const lower = name.toLowerCase();
  if (/\.(png|jpe?g|gif|webp|avif|bmp|ico)$/.test(lower)) {
    return "image";
  }
  if (/\.(mp4|webm|mov)$/.test(lower)) {
    return "video";
  }
  if (/\.(mp3|ogg|wav|flac|m4a)$/.test(lower)) {
    return "audio";
  }
  if (lower.endsWith(".pdf")) {
    return "pdf";
  }
  if (
    /\.(txt|log|md|csv|json|ya?ml|toml|ini|conf|xml|html?|css|s?css|less|js|mjs|cjs|ts|tsx|jsx|php|py|rb|go|rs|java|c|h|cpp|sh|sql|env|htaccess|vue|svelte|twig|tpl)$/.test(
      lower,
    ) ||
    /^\.?[a-z0-9_-]*rc$/.test(lower) ||
    ["dockerfile", "makefile", ".htaccess", ".gitignore", ".env"].includes(lower)
  ) {
    return "text";
  }
  return "none";
}
