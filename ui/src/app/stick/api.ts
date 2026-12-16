import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { Job } from "@/lib/changes";
import { page } from "../identity/page";
import { useResourceUpdates } from "../settings/live";

export type Stick = Schemas["CoreUsbStick"];
export type StickStatus = Schemas["USBStickStatus"];
export type PoolChoice = Schemas["PoolChoice"];
export type PanelCopy = Schemas["PanelCopy"];
export type SpareChoice = Schemas["SpareChoice"];

export const stickKey = ["usb-stick"] as const;

/** Who may see the stick, and who may change what the server starts from and keeps. */
export const stickReadPermission = "core.usb_stick.read";
export const stickUpdatePermission = "core.usb_stick.update";

/** The stick the server runs from, kept current; null on a server with a system disk. */
export function useStick() {
  const api = useApi();
  useResourceUpdates(["core.usb_stick"], [stickKey]);
  return useQuery({
    queryKey: [...stickKey, "stick"],
    queryFn: async (): Promise<Stick | null> =>
      (await unwrap(api.GET("/api/v1/core/usb-stick"))).items?.[0] ?? null,
  });
}

/** The server's pools, as places for its own data. */
export function useStickPools(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...stickKey, "pools"],
    queryFn: async (): Promise<PoolChoice[]> =>
      (await unwrap(api.GET("/api/v1/core/usb-stick/pools"))).pools ?? [],
    enabled,
  });
}

// How often the page looks for sticks that were plugged in or pulled out.
const lookEvery = 5000;

/** The USB sticks beside the one the server runs from. */
export function useSpares(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...stickKey, "spares"],
    queryFn: async (): Promise<SpareChoice[]> =>
      (await unwrap(api.GET("/api/v1/core/usb-stick/spares"))).sticks ?? [],
    enabled,
    refetchInterval: lookEvery,
  });
}

/** The encrypted copies of a panel's settings on the stick, the newest first. */
export function useStickCopies(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...stickKey, "copies"],
    queryFn: async (): Promise<PanelCopy[]> =>
      (await unwrap(api.GET("/api/v1/core/usb-stick/copies"))).copies ?? [],
    enabled,
  });
}

/** Has the panel make a copy of its settings, with the name it gives the file. */
export async function downloadCopy(api: ApiClient): Promise<{ name: string; file: Blob }> {
  const answer = await api.GET("/api/v1/core/usb-stick/copy", { parseAs: "blob" });
  const file = (await unwrap(Promise.resolve(answer))) as unknown as Blob;
  const name = /filename="?([^";]+)"?/.exec(
    answer.response.headers.get("Content-Disposition") ?? "",
  )?.[1];
  return { name: name ?? "settings.age", file };
}

/** Sends the panel a copy of a panel's settings to bring back, as it is. */
export async function uploadCopy(api: ApiClient, file: File): Promise<void> {
  const body = new Uint8Array(await file.arrayBuffer());
  await unwrap(
    api.PUT("/api/v1/core/usb-stick/copy", {
      body: body as unknown as string,
      bodySerializer: (b: unknown) => b as BodyInit,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

// How often a page that waits for the server asks whether it's there, and
// when it says that something may be wrong, in milliseconds.
const askEvery = 1500;
const lateAfter = 10 * 60_000;

/**
 * Asks the panel for the job that restarts the server, or for anything when
 * there is none. Answering means the panel does, or the page that says
 * which disks are missing. Other answers come from what stands in front of
 * them, or nothing does.
 */
async function answer(
  api: ApiClient,
  job: string | undefined,
): Promise<{ answers: boolean; signedOut?: boolean; failed?: Job["error"] }> {
  try {
    const signal = AbortSignal.timeout(5000);
    const { data, error, response } = job
      ? await api.GET("/api/v1/jobs/{id}", { params: { path: { id: job } }, signal })
      : await api.GET("/api/v1/core/usb-stick", { signal });
    const waits = (error as { code?: string } | undefined)?.code === "stick.waiting";
    const asked = job ? (data as Job | undefined) : undefined;
    return {
      answers: response.status < 500 || waits,
      signedOut: response.status === 401,
      ...(asked?.state === "failed" ? { failed: asked.error } : {}),
    };
  } catch {
    return { answers: false };
  }
}

/**
 * Waits for the panel to go away and come back, as it does while the
 * server restarts, then loads a path afresh, since the server may be
 * another one by then. It says whether that takes unusually long, and why
 * there is nothing to wait for when the job that restarts it fails.
 */
export function useComeback(
  to: string,
  job?: string,
): { late: boolean; failed: { error: Job["error"] } | null } {
  const api = useApi();
  const [late, setLate] = useState(false);
  const [failed, setFailed] = useState<{ error: Job["error"] } | null>(null);
  useEffect(() => {
    let stopped = false;
    let away = false;
    let timer: ReturnType<typeof setTimeout>;
    const ask = async () => {
      const now = await answer(api, job);
      if (stopped) {
        return;
      }
      if (now.signedOut || (now.answers && away)) {
        page.load(to);
        return;
      }
      if ("failed" in now) {
        setFailed({ error: now.failed });
        return;
      }
      away ||= !now.answers;
      timer = setTimeout(() => void ask(), askEvery);
    };
    timer = setTimeout(() => void ask(), askEvery);
    const slow = setTimeout(() => setLate(true), lateAfter);
    return () => {
      stopped = true;
      clearTimeout(timer);
      clearTimeout(slow);
    };
  }, [api, to, job]);
  return { late, failed };
}
