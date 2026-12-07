import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useChangeFlow } from "@/app/screens/changes/flow";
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
import { ChangeDialog } from "../change-dialog";
import { useHostingKind } from "../components";
import { m } from "../ids";

/**
 * The module's own settings: how often accounts' usage is measured, how
 * long a terminated account's data is kept, and the brand and help the
 * server's own customers' emails show. They are the module's core.module
 * resource's, changed like any other.
 */
export default function GeneralSettings() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const allowed = usePermission();
  const moduleKind = useHostingKind("core.module");
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({ onApplied: () => setOpen(false) });
  const info = useQuery({
    queryKey: ["modules", "hosting"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "hosting" } } })),
  });
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={t(m("hosting.settings.loadFailed"))}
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
        note={t(m("hosting.settings.readOnly"))}
      >
        <SchemaForm
          schema={schema}
          initialValue={spec.settings ?? {}}
          mode="update"
          submitLabel={t(m("hosting.preview"))}
          {...moduleSettingsWords(intl, "hosting")}
          onSubmit={(result) => {
            if (!allowed("core.module.update")) {
              return;
            }
            const settings = (result.spec ?? {}) as Record<string, unknown>;
            setOpen(true);
            flow
              .preview({
                send: (options) =>
                  updateResource(
                    api,
                    moduleKind,
                    current.id,
                    { spec: { ...spec, settings }, revision: current.revision },
                    options,
                  ),
              })
              .catch(() => {});
          }}
        />
        <ChangeDialog
          open={open}
          onOpenChange={setOpen}
          title={t(m("hosting.settings.change"))}
          flow={flow}
        />
      </SettingsContent>
    </Card>
  );
}
