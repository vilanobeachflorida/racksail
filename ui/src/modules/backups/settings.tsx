import { useQuery } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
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
import { useKind } from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";
import { useBackupsChange } from "./parts";

/**
 * The module's own settings: how many backups run at once, the window
 * daily and weekly backups are spread over, how often space is given back,
 * the monthly restore tests and how long snapshots, archives and the key
 * are kept. They are the module's core.module resource's, changed like any
 * other.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useBackupsChange();
  const info = useQuery({
    queryKey: ["modules", "backups"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "backups" } } })),
  });
  const moduleKind = useKind("core.module").kind;
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("backups.settings.failed"))}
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
        note={intl.formatMessage(m("backups.settings.readOnly"))}
      >
        <SchemaForm
          schema={schema}
          initialValue={spec.settings ?? {}}
          mode="update"
          submitLabel={intl.formatMessage(m("backups.form.preview"))}
          {...moduleSettingsWords(intl, "backups")}
          onSubmit={(result) => {
            if (!allowed("core.module.update")) {
              return;
            }
            const settings = (result.spec ?? {}) as Record<string, unknown>;
            change.launch({
              title: intl.formatMessage(m("backups.settings.change")),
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

export default function BackupsSettings() {
  return (
    <BackupsMessages>
      <Settings />
    </BackupsMessages>
  );
}
