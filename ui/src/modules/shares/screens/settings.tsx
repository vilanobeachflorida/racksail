import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { SchemaForm } from "@/design/components/schema-form";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { defaultValue } from "@/lib/forms/model";
import type { JSONSchema } from "@/lib/schema";
import { m, useChange, withScreenMessages } from "../parts";

/** The settings' fields, in the person's language. */
const labels: Record<string, Parameters<typeof m>[0]> = {
  workgroup: "shares.settings.workgroup",
  serverString: "shares.settings.serverString",
  allowFrom: "shares.settings.allowFrom",
  webdavHost: "shares.settings.webdavHost",
  mdns: "shares.settings.mdns",
  wsDiscovery: "shares.settings.wsDiscovery",
  lockoutAttempts: "shares.settings.lockoutAttempts",
  lockoutMinutes: "shares.settings.lockoutMinutes",
};

/**
 * The module's own settings: the workgroup and name computers see, whether
 * the server is announced to Macs and Windows, the networks that may reach
 * SMB and NFS shares, where WebDAV is served, and how many wrong passwords
 * lock a share user out for how long. They are the module's core.module
 * resource's, changed like any other.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const change = useChange();
  const info = useQuery({
    queryKey: ["modules", "shares"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "shares" } } })),
  });
  const moduleKind = kinds.data?.find((k) => k.name === "core.module");
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("shares.settings.loadFailed"))}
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
  // Settings left out mean their defaults, such as the announcements that
  // are on until someone turns them off, so the form shows those.
  const defaults = (defaultValue(schema, schema) ?? {}) as Record<string, unknown>;
  return (
    <Card>
      <Content readOnly={!allowed("core.module.update")}>
        <SchemaForm
          schema={schema}
          initialValue={{ ...defaults, ...spec.settings }}
          mode="update"
          submitLabel={intl.formatMessage(m("shares.settings.save"))}
          label={(field) => {
            const id = labels[field.path];
            return id ? intl.formatMessage(m(id)) : undefined;
          }}
          onSubmit={(result) => {
            if (!allowed("core.module.update")) {
              return;
            }
            const settings = (result.spec ?? {}) as Record<string, unknown>;
            change.start(intl.formatMessage(m("shares.settings.change")), undefined, {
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
      </Content>
    </Card>
  );
}

/**
 * The settings' card, which shows someone who may see the settings but
 * not change them every field and the button turned off, and says why.
 */
function Content({ readOnly, children }: { readOnly: boolean; children: ReactNode }) {
  const intl = useIntl();
  return (
    <CardContent className="flex flex-col gap-4">
      {readOnly ? (
        <Alert tone="info">{intl.formatMessage(m("shares.settings.readOnly"))}</Alert>
      ) : null}
      <fieldset disabled={readOnly} className="contents">
        {children}
      </fieldset>
    </CardContent>
  );
}

export default withScreenMessages(Settings);
