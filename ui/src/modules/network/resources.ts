import type { ResourceQuery } from "@/app/screens/resources/api";
import { type Kind, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import type { Typed } from "./api";

/** One of the panel's kinds, by name, once the kinds have loaded. */
export function useKind(name: string): Kind | undefined {
  return useKinds().data?.find((k) => k.name === name);
}

/** A kind and its resources, kept current, with their specs and statuses as the kind has them. */
export function useTypedList<Spec, Status>(name: string, query?: ResourceQuery) {
  const kind = useKind(name);
  const list = useResourceList(kind, query);
  return {
    kind,
    items: list.data?.items as Typed<Spec, Status>[] | undefined,
    error: list.error,
    loading: list.isPending,
    refetch: list.refetch,
  };
}
