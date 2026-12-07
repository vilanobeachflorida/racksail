import { useQuery } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { moduleSettingsWords } from "@/app/screens/resources/words";
import { SettingsContent } from "@/app/settings/read-only";
import { SchemaForm } from "@/design/components/schema-form";
import { Card } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import { useChange } from "./change";
import { FilesMessages } from "./i18n";
import { m } from "./parts";

/**
 * The module's own settings: how long terminals stay open idle, whether
 * admins may open the root terminal, and how long the terminal log and the
 * trash keep what they hold. They are the module's core.module resource's,
 * changed like any other.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const change = useChange();
  const info = useQuery({
    queryKey: ["modules", "files"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "files" } } })),
  });
  const moduleKind = kinds.data?.find((k) => k.name === "core.module");
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.settings.loadFailed"))}
        error={info.error ?? resource.error}
        onRetry={() => {
          void info.refetch();
          void resource.refetch();
        }}
      />
    );
  }
  const schema = info.data?.manifest.settings as JSONSchema | undefined;
  if (!schema || !resource.data || !moduleKind) {
    return <Skeleton className="h-48 w-full" />;
  }
  const current = resource.data;
  const spec = (current.spec ?? {}) as { settings?: Record<string, unknown> };
  return (
    <Card>
      <SettingsContent
        readOnly={!allowed("core.module.update")}
        note={intl.formatMessage(m("files.settings.readOnly"))}
      >
        <SchemaForm
          schema={schema}
          initialValue={spec.settings ?? {}}
          mode="update"
          submitLabel={intl.formatMessage(m("files.settings.save"))}
          {...moduleSettingsWords(intl, "files")}
          onSubmit={(result) => {
            if (!allowed("core.module.update")) {
              return;
            }
            const settings = (result.spec ?? {}) as Record<string, unknown>;
            change.start(intl.formatMessage(m("files.settings.change")), undefined, {
              send: (options) =>
                updateResource(
                  api,
                  moduleKind,
                  current.id,
                  { spec: { ...spec, settings }, revision: current.revision },
                  options,
                ),
            });
          }}
        />
        {change.dialog}
      </SettingsContent>
    </Card>
  );
}

export default function FilesSettings() {
  return (
    <FilesMessages>
      <Settings />
    </FilesMessages>
  );
}
