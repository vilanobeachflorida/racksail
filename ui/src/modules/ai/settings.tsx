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
import { useKind, useStatus } from "./api";
import { AiMessages } from "./catalog";
import { m } from "./ids";
import { NoModel, useAiChange } from "./parts";

/**
 * The assistant's own settings: the permission mode new conversations
 * start in, how long conversations are kept, the default model and the
 * model of each job, local only, the rounds of tools an answer may take
 * and the admin shell tool. They are the module's core.module resource's,
 * changed like any other. Without a model yet, it says so above them.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useAiChange();
  const info = useQuery({
    queryKey: ["modules", "ai"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "ai" } } })),
  });
  const moduleKind = useKind("core.module").kind;
  const resource = useResource(moduleKind, info.data?.resource);
  const status = useStatus();
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("ai.settings.failed"))}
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
    <div className="flex flex-col gap-4">
      {status.isError ? (
        <ErrorState
          title={intl.formatMessage(m("ai.status.failed"))}
          error={status.error}
          onRetry={() => void status.refetch()}
        />
      ) : null}
      {status.data && !status.data.configured ? <NoModel /> : null}
      <Card>
        <SettingsContent
          readOnly={!allowed("core.module.update")}
          note={intl.formatMessage(m("ai.settings.readOnly"))}
        >
          <SchemaForm
            schema={schema}
            initialValue={spec.settings ?? {}}
            mode="update"
            submitLabel={intl.formatMessage(m("ai.settings.preview"))}
            {...moduleSettingsWords(intl, "ai")}
            onSubmit={(result) => {
              if (!allowed("core.module.update")) {
                return;
              }
              const settings = (result.spec ?? {}) as Record<string, unknown>;
              change.launch({
                title: intl.formatMessage(m("ai.settings.change")),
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
    </div>
  );
}

export default function AiSettings() {
  return (
    <AiMessages>
      <Settings />
    </AiMessages>
  );
}
