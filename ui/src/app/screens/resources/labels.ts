import { useMemo } from "react";
import { useIntl } from "react-intl";
import { useModules } from "@/app/modules";
import { type ResourceChange, resourceTitle } from "@/lib/changes";
import { sentence } from "@/lib/utils";
import { actionTitle, kindText, kindTitle, useKinds } from "./kinds";

/**
 * Names for the change preview, in the person's language: a kind's, an
 * action's, a resource's from its kind's title field, which critical
 * changes ask to be typed, and the one the preview shows for a resource.
 */
export function useKindLabels() {
  const intl = useIntl();
  const kinds = useKinds().data;
  const modules = useModules();
  return useMemo(() => {
    const find = (name: string) => kinds?.find((k) => k.name === name);
    const resourceName = (change: ResourceChange) =>
      resourceTitle(change, find(change.kind)?.ui.titleField);
    return {
      // The catalogs name the core's kinds before the panel lists them.
      kind: (name: string) => {
        const kind = find(name);
        return kind ? kindTitle(intl, kind) : kindText(intl, name, "title", name);
      },
      action: (change: ResourceChange) => {
        const name = change.action ?? "";
        const action = find(change.kind)?.actions?.find((a) => a.name === name);
        return action
          ? actionTitle(intl, { name: change.kind }, action)
          : kindText(intl, change.kind, `actions.${name}.title`, sentence(name));
      },
      resourceName,
      /** The name the preview shows, from name when a screen has its own way. */
      resourceLabel: (change: ResourceChange, name = resourceName) => {
        // A module's resource holds the module's id; people know the
        // module by its name.
        if (change.kind === "core.module") {
          const id = resourceTitle(change, "module");
          const module = modules.find((m) => m.id === id);
          if (module) {
            return intl.formatMessage(module.name);
          }
        }
        return name(change);
      },
    };
  }, [intl, kinds, modules]);
}
