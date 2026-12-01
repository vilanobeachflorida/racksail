import { useQuery } from "@tanstack/react-query";
import { useSession } from "@/app/identity/session";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

/*
 * What the machines' screens read from the panel besides the kinds'
 * generic operations: the server's hardware, the templates Racksail comes
 * with, a libvirt definition read for an import, the servers a machine
 * can move to, and uploads to the ISO library, which go in pieces.
 */

export type MachineSpec = Schemas["VmsMachineSpec"];
export type MachineStatus = Schemas["VmsMachineStatus"];
export type ISOSpec = Schemas["VmsISOSpec"];
export type ISOStatus = Schemas["VmsISOStatus"];
export type TemplateSpec = Schemas["VmsTemplateSpec"];
export type BuiltinTemplate = Schemas["VmsBuiltinTemplate"];
export type Imported = Schemas["VmsImported"];
export type Upload = Schemas["VmsUpload"];
export type PCIReport = Schemas["VmsPCIReport"];
export type USBReport = Schemas["VmsUSBReport"];
export type IOMMUGroup = Schemas["VmsIOMMUGroup"];
export type Snapshot = Schemas["VmsSnapshot"];
export type NIC = Schemas["VmsNIC"];
export type Disk = Schemas["VmsDisk"];
export type MigrationTarget = Schemas["VmsMigrationTarget"];

export type HostReport = Awaited<ReturnType<typeof getHost>>;
export type Catalog = Awaited<ReturnType<typeof getCatalog>>;

export const machineKind = "vms.machine";
export const isoKind = "vms.iso";
export const templateKind = "vms.template";

/** A machine as the panel answers with it, its spec and status typed. */
export type Machine = Resource & { spec: MachineSpec; status?: MachineStatus | null };
export type ISO = Resource & { spec: ISOSpec; status?: ISOStatus | null };
export type Template = Resource & { spec: TemplateSpec };

export const asMachine = (r: Resource) => r as Machine;
export const asISO = (r: Resource) => r as ISO;
export const asTemplate = (r: Resource) => r as Template;

/** A list the panel may answer with as null when it's empty, as a list. */
export function list<T>(items: readonly T[] | null | undefined): T[] {
  return items ? [...items] : [];
}

/** The module's kinds, once the panel has described them. */
export function useVmsKinds() {
  const kinds = useKinds();
  const find = (name: string): Kind | undefined => kinds.data?.find((k) => k.name === name);
  return {
    machine: find(machineKind),
    iso: find(isoKind),
    template: find(templateKind),
    kinds: kinds.data ?? [],
    pending: kinds.isPending,
    error: kinds.error,
    refetch: () => void kinds.refetch(),
  };
}

/** Whose new machines and images are: the person's account, or the server for everyone else. */
export interface Owner {
  level: "server" | "account";
  id?: string;
}

/** Where the signed-in person's new resources go: their account when they belong to one, the server otherwise. */
export function useHomeOwner(): Owner {
  const { session } = useSession();
  const home = session?.user.home;
  return home?.level === "account" && home.id
    ? { level: "account", id: home.id }
    : { level: "server" };
}

/** An owner as the API's owner parameter writes it. */
export function ownerParam(owner: Owner): string {
  return owner.level === "account" && owner.id ? `account:${owner.id}` : "server";
}

export function getHost(api: ApiClient) {
  return unwrap(api.GET("/api/v1/vms/host"));
}

/** The server's hardware for machines: what it can do, its devices by IOMMU group and its USB devices. */
export function useHost(enabled = true) {
  const api = useApi();
  return useQuery({ queryKey: ["vms", "host"], queryFn: () => getHost(api), enabled });
}

export function getCatalog(api: ApiClient, owner: Owner) {
  return unwrap(
    api.GET("/api/v1/vms/catalog", { params: { query: { owner: ownerParam(owner) } } }),
  );
}

/** The templates Racksail comes with, and where the virtio drivers come from. */
export function useCatalog() {
  const api = useApi();
  const owner = useHomeOwner();
  return useQuery({
    queryKey: ["vms", "catalog", ownerParam(owner)],
    queryFn: () => getCatalog(api, owner),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** Reads a libvirt definition into the machine it becomes, without making anything. */
export function inspectImport(
  api: ApiClient,
  owner: Owner,
  definition: string,
  paths: Record<string, string>,
): Promise<Imported> {
  return unwrap(
    api.POST("/api/v1/vms/imports/inspect", {
      params: { query: { owner: ownerParam(owner) } },
      body: { definition, ...(Object.keys(paths).length > 0 ? { paths } : {}) },
    }),
  );
}

/** The servers of the cluster a machine could move to, and why not. */
export function useTargets(id: string, enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: ["vms", "targets", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/vms/machines/{id}/targets", { params: { path: { id } } })),
    enabled,
  });
}

/** The permission a machine's console takes. */
export const consolePermission = "vms.machine.console";

/** Where a machine's console answers, as a WebSocket. */
export function consolePath(id: string, kind: "serial" | "vga"): string {
  return `/api/v1/vms/machines/${encodeURIComponent(id)}/console?kind=${kind}`;
}

/** Where a machine's screen is in the panel. */
export function machinePath(id: string): string {
  return `/vms/machines/${encodeURIComponent(id)}`;
}
