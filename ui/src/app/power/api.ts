import { useQuery } from "@tanstack/react-query";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useResourceUpdates } from "../settings/live";

export type Server = Schemas["CoreServer"];

const serverKey = ["server"] as const;

/** The server the panel runs on, kept current. */
export function useServer() {
  const api = useApi();
  useResourceUpdates(["core.server"], [serverKey]);
  return useQuery({
    queryKey: serverKey,
    queryFn: async (): Promise<Server | null> =>
      (await unwrap(api.GET("/api/v1/core/server"))).items?.[0] ?? null,
  });
}
