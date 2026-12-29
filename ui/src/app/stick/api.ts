import { useQuery } from "@tanstack/react-query";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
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
