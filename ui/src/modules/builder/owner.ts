import { kindOfId, resourcePath, useKinds } from "@/app/screens/resources/kinds";

/** Where the resource a recipe was made for is shown, once the panel knows its kind. */
export function useOwnerPath(owner: string | undefined): string | undefined {
  const kinds = useKinds();
  if (!owner || !kinds.data) {
    return undefined;
  }
  const kind = kindOfId(kinds.data, owner);
  return kind ? resourcePath(kind, owner) : undefined;
}
