import { useQuery } from "@tanstack/react-query";
import { ShieldCheck } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ScreenMessages } from "@/app/screens/catalog";
import { updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { SchemaForm } from "@/design/components/schema-form";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import { SecurityMessages } from "./catalog";
import { useSecurityChange } from "./change";
import { m } from "./ids";

type ModuleSpec = Schemas["ModuleSpec"];
type Upstream = Schemas["Upstream"];

/** The settings' fields, in the person's language. */
const labels: Record<string, Parameters<typeof m>[0]> = {
  maxFileMB: "security.settings.maxFileMB",
  signatureChecks: "security.settings.signatureChecks",
  quarantineDays: "security.settings.quarantineDays",
  blockDeploys: "security.settings.blockDeploys",
};

/**
 * The module's settings, which are its core.module resource's and change
 * like any other: the software only installed once an admin allows it,
 * such as ClamAV, and how scans, the quarantine and deploy checks behave.
 */
function Settings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const change = useSecurityChange();
  const info = useQuery({
    queryKey: ["modules", "security"],
    queryFn: () =>
      unwrap(api.GET("/api/v1/modules/{id}", { params: { path: { id: "security" } } })),
  });
  const moduleKind = kinds.data?.find((k) => k.name === "core.module");
  const resource = useResource(moduleKind, info.data?.resource);
  if (info.isError || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("security.settings.loadFailed"))}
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
    return <Skeleton className="h-64 w-full" />;
  }
  const current = resource.data;
  const spec = (current.spec ?? {}) as ModuleSpec;
  const canEdit = allowed("core.module.update");
  const optIn = (info.data?.manifest.upstream ?? []).filter((u) => u.optIn);
  const save = (next: ModuleSpec, title: string, description?: string) =>
    change.start(title, description, {
      send: (options) =>
        updateResource(
          api,
          moduleKind,
          current.id,
          { spec: next, revision: current.revision },
          options,
        ),
    });
  return (
    <div className="flex flex-col gap-6">
      {optIn.map((u) => (
        <OptIn
          key={u.id}
          upstream={u}
          allowed={(spec.optIn ?? []).includes(u.id)}
          canEdit={canEdit}
          onAllow={() =>
            save(
              { ...spec, optIn: [...(spec.optIn ?? []), u.id] },
              intl.formatMessage(m("security.settings.allowTitle"), { name: u.name }),
              intl.formatMessage(m("security.settings.allowDescription"), { name: u.name }),
            )
          }
          onStop={() =>
            save(
              { ...spec, optIn: (spec.optIn ?? []).filter((id) => id !== u.id) },
              intl.formatMessage(m("security.settings.stopTitle"), { name: u.name }),
              intl.formatMessage(m("security.settings.stopDescription"), { name: u.name }),
            )
          }
        />
      ))}
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("security.settings.behaviour"))}</CardTitle>
          <CardDescription>
            {intl.formatMessage(m("security.settings.behaviourHelp"))}
          </CardDescription>
        </CardHeader>
        <CardContent>
          {canEdit ? (
            <SchemaForm
              schema={schema}
              initialValue={spec.settings ?? {}}
              mode="update"
              submitLabel={intl.formatMessage(m("security.settings.save"))}
              label={(field) => {
                const id = labels[field.path];
                return id ? intl.formatMessage(m(id)) : undefined;
              }}
              onSubmit={(result) => {
                const settings = (result.spec ?? {}) as Record<string, unknown>;
                save({ ...spec, settings }, intl.formatMessage(m("security.settings.change")));
              }}
            />
          ) : (
            <SettingsList schema={schema} values={spec.settings ?? {}} />
          )}
        </CardContent>
      </Card>
      {change.dialog}
    </div>
  );
}

/** The settings as they are, for someone who may see but not change them. */
function SettingsList({ schema, values }: { schema: JSONSchema; values: Record<string, unknown> }) {
  const intl = useIntl();
  return (
    <div className="flex flex-col gap-4 text-sm">
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[1fr_auto]">
        {Object.entries(schema.properties ?? {}).map(([key, field]) => {
          const id = labels[key];
          const value = values[key] ?? field.default;
          return (
            <div key={key} className="contents">
              <dt className="text-muted-foreground">
                {id ? intl.formatMessage(m(id)) : (field.title ?? key)}
              </dt>
              <dd className="font-medium">
                {typeof value === "boolean"
                  ? intl.formatMessage(m("security.settings.on"), { on: String(value) })
                  : String(value ?? "")}
              </dd>
            </div>
          );
        })}
      </dl>
      <p className="text-muted-foreground">{intl.formatMessage(m("security.settings.readOnly"))}</p>
    </div>
  );
}

/** Software installed only once an admin allows it, and whether they did. */
function OptIn({
  upstream: u,
  allowed,
  canEdit,
  onAllow,
  onStop,
}: {
  upstream: Upstream;
  allowed: boolean;
  canEdit: boolean;
  onAllow: () => void;
  onStop: () => void;
}) {
  const intl = useIntl();
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          <ShieldCheck className="size-5" aria-hidden="true" />
          {u.name}
          <Badge variant={allowed ? "success" : "outline"}>
            {intl.formatMessage(m("security.settings.allowed"), { allowed: String(allowed) })}
          </Badge>
        </CardTitle>
        <CardDescription>
          {intl.formatMessage(m("security.settings.optInHelp"), { name: u.name })}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
        <p className="text-muted-foreground">
          {intl.formatMessage(m("security.settings.software"), {
            license: u.license,
            download: u.downloadMB ?? 0,
            disk: u.diskMB ?? 0,
          })}
        </p>
        {canEdit ? (
          <div>
            {allowed ? (
              <Button variant="outline" onClick={onStop}>
                {intl.formatMessage(m("security.settings.stop"), { name: u.name })}
              </Button>
            ) : (
              <Button variant="outline" onClick={onAllow}>
                {intl.formatMessage(m("security.settings.allow"), { name: u.name })}
              </Button>
            )}
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}

export default function SecuritySettings() {
  return (
    <ScreenMessages>
      <SecurityMessages>
        <Settings />
      </SecurityMessages>
    </ScreenMessages>
  );
}
