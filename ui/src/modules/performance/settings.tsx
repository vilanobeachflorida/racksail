import { useQuery } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { SchemaForm } from "@/design/components/schema-form";
import { Card, CardContent } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import { PerformanceMessages } from "./catalog";
import { m, useChange } from "./parts";

/** The settings' fields, in the person's language. */
const labels: Record<string, Parameters<typeof m>[0]> = {
  collectMinutes: "performance.settings.collectMinutes",
  retentionDays: "performance.settings.retentionDays",
  slowRequestMs: "performance.settings.slowRequestMs",
  manualDefaults: "performance.settings.manualDefaults",
};

/**
 * The module's own settings: how often sites and database servers are
 * measured, how long measurements are kept, when a request counts as
 * slow, and whether new sites and servers get the measured defaults.
 * They are the module's core.module resource's, changed like any other.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const change = useChange();
  const info = useQuery({
    queryKey: ["modules", "performance"],
    queryFn: () =>
      unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "performance" } } })),
  });
  const moduleKind = kinds.data?.find((k) => k.name === "core.module");
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("performance.settings.loadFailed"))}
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
          submitLabel={intl.formatMessage(m("performance.settings.save"))}
          label={(field) => {
            const id = labels[field.path];
            return id ? intl.formatMessage(m(id)) : undefined;
          }}
          onSubmit={(result) => {
            if (!allowed("core.module.update")) {
              return;
            }
            const settings = (result.spec ?? {}) as Record<string, unknown>;
            change.start(intl.formatMessage(m("performance.settings.change")), undefined, {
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

export default function PerformanceSettings() {
  return (
    <PerformanceMessages>
      <Settings />
    </PerformanceMessages>
  );
}
