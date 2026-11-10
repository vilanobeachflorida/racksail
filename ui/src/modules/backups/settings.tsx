import { useQuery } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { useResource } from "@/app/screens/resources/queries";
import { SchemaForm } from "@/design/components/schema-form";
import { Card, CardContent } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import { useKind } from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";
import { useBackupsChange } from "./parts";

/** The settings' fields, in the person's language. */
const labels: Record<string, Parameters<typeof m>[0]> = {
  concurrency: "backups.settings.concurrency",
  windowStart: "backups.settings.windowStart",
  windowHours: "backups.settings.windowHours",
  pruneDays: "backups.settings.pruneDays",
  restoreTests: "backups.settings.restoreTests",
  testSampleMB: "backups.settings.testSampleMB",
  snapshotKeepDays: "backups.settings.snapshotKeepDays",
  archiveKeepDays: "backups.settings.archiveKeepDays",
  rotateKeyDays: "backups.settings.rotateKeyDays",
};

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
      <CardContent>
        <SchemaForm
          schema={schema}
          initialValue={spec.settings ?? {}}
          mode="update"
          submitLabel={intl.formatMessage(m("backups.form.preview"))}
          label={(field) => {
            const id = labels[field.path];
            return id ? intl.formatMessage(m(id)) : undefined;
          }}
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
      </CardContent>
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
