import { useMemo } from "react";
import { useIntl } from "react-intl";
import { useBrandName } from "@/app/brand";
import { useModules } from "@/app/modules";
import {
  type Actor,
  type ChangeSource,
  type ResourceChange,
  resourceTitle,
  sourceName,
} from "@/lib/changes";
import { sentence } from "@/lib/utils";
import { actionTitle, kindText, kindTitle, useKinds } from "./kinds";

/**
 * The names people know who took part in a change by: a module's hooks
 * and the panel's own work for a module by the module's name, the panel's
 * other hooks and work by its brand, add-ons and rules by their own names.
 */
export function useSourceLabels() {
  const intl = useIntl();
  const modules = useModules();
  const brand = useBrandName();
  return useMemo(() => {
    const moduleName = (id: string) => {
      const module = modules.find((m) => m.id === id);
      return module ? intl.formatMessage(module.name) : undefined;
    };
    return {
      source: (source: ChangeSource) => {
        switch (source.type) {
          case "module":
            return moduleName(source.name ?? "") ?? sourceName(source);
          case "core":
            return brand;
          default:
            return sourceName(source);
        }
      },
      actor: (actor: Actor) => {
        if (actor.type !== "system") {
          return actor.name;
        }
        // The panel acts for a module under the module's id, sometimes
        // followed by what the module was doing, such as "performance
        // auto-tune", and as other parts of itself under their own.
        const first = actor.name.split(" ")[0] ?? "";
        return moduleName(actor.name) ?? moduleName(first) ?? brand;
      },
    };
  }, [intl, modules, brand]);
}

/**
 * Names for the change preview, in the person's language: a kind's, an
 * action's, a resource's from its kind's title field, which critical
 * changes ask to be typed, the one the preview shows for a resource, and
 * those of who took part.
 */
export function useKindLabels() {
  const intl = useIntl();
  const kinds = useKinds().data;
  const modules = useModules();
  const sources = useSourceLabels();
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
      /** A contributor's name, such as a module's for its hooks. */
      source: sources.source,
      /** Who made a change, such as a module's name for its own work. */
      actor: sources.actor,
    };
  }, [intl, kinds, modules, sources]);
}
