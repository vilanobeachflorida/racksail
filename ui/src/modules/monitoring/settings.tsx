import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource, updateResource } from "@/app/screens/resources/api";
import {
  fieldLabel,
  formHints,
  groupLabel,
  useKindSchemas,
  valueLabel,
} from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { useResourceList } from "@/app/screens/resources/queries";
import { SchemaForm } from "@/design/components/schema-form";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { JSONSchema } from "@/lib/schema";
import { kindNames, type SettingsSpec, type SettingsStatus, typed, useKind } from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";

/**
 * How long metrics, journals and access logs are kept, how visitors are
 * counted, which early warnings and security checks run, and where metrics
 * go besides the panel. Monitoring makes the settings the first time it
 * runs; once someone deletes them the defaults apply, and the next save
 * creates them again.
 */
function Settings() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const labels = useKindLabels();
  const { kind, error: kindError } = useKind(kindNames.settings);
  const schemas = useKindSchemas(kind?.name);
  const list = useResourceList(kind);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow();
  const hints = useMemo(() => (kind ? formHints(kind) : undefined), [kind]);
  const current = (list.data?.items ?? []).find((r) => !r.deletedAt);
  const settings = current ? typed<SettingsSpec, SettingsStatus>(current) : undefined;
  const error = kindError ?? schemas.error ?? list.error;
  if (error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.settings.failed"))}
        error={error}
        onRetry={() => {
          void schemas.refetch();
          void list.refetch();
        }}
      />
    );
  }
  const schema = schemas.data?.spec as JSONSchema | undefined;
  if (!kind || !schema || list.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  const may = allowed(current ? "monitoring.settings.update" : "monitoring.settings.create");
  const exported = settings?.status?.export;
  return (
    <div className="flex flex-col gap-4">
      {exported?.lastError ? (
        <Alert tone="warning" title={intl.formatMessage(m("monitoring.settings.exportFailing"))}>
          {exported.lastError}
        </Alert>
      ) : exported?.lastAt ? (
        <Alert tone="success" title={intl.formatMessage(m("monitoring.settings.exportWorks"))}>
          {intl.formatMessage(m("monitoring.settings.exportLast"), {
            when: f.relative(new Date(exported.lastAt)),
            points: exported.points ?? 0,
          })}
        </Alert>
      ) : null}
      <Card>
        <CardContent className="pt-4">
          <SchemaForm
            schema={schema}
            root={schema}
            {...(hints ? { hints } : {})}
            initialValue={settings?.spec ?? {}}
            mode={current ? "update" : "create"}
            label={(field) => fieldLabel(intl, kind.name, field.path)}
            groupLabel={(name) => groupLabel(intl, kind.name, name)}
            // A list's choices are its items', named as the list's own.
            optionLabel={(field, value) =>
              valueLabel(intl, kind.name, field.path.replace(/\[\]$/, ""), value)
            }
            submitLabel={intl.formatMessage(m("monitoring.settings.review"))}
            busy={flow.state.step === "previewing"}
            onSubmit={(result) => {
              if (!may) {
                return;
              }
              const secrets =
                Object.keys(result.secrets).length > 0 ? { secrets: result.secrets } : {};
              setOpen(true);
              flow
                .preview({
                  carriesSecrets: Object.keys(result.secrets).length > 0,
                  send: (options) =>
                    current
                      ? updateResource(
                          api,
                          kind,
                          current.id,
                          { spec: result.spec, revision: current.revision, ...secrets },
                          options,
                        )
                      : createResource(
                          api,
                          kind,
                          { spec: result.spec, scope: { level: "server" }, ...secrets },
                          options,
                        ),
                })
                .catch(() => {});
            }}
          />
        </CardContent>
      </Card>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m("monitoring.settings.change"))}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </div>
  );
}

export default function MonitoringSettings() {
  return (
    <MonitoringMessages>
      <Settings />
    </MonitoringMessages>
  );
}
