import { useQueryClient } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { updateResource } from "@/app/screens/resources/api";
import {
  fieldLabel,
  formHints,
  groupLabel,
  type Kind,
  useKindSchemas,
  useKinds,
  valueLabel,
} from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { resourcesKey } from "@/app/screens/resources/queries";
import { SchemaFields } from "@/app/screens/resources/values";
import { SchemaForm } from "@/design/components/schema-form";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import type { FieldHint } from "@/lib/forms/model";
import type { JSONSchema } from "@/lib/schema";
import type { Machine } from "../../api";
import { m } from "../../m";

type FieldProblem = NonNullable<Problem["errors"]>[number];

/** The server's problems with the settings' fields, where the form shows them. */
export function specProblems(error: unknown): { fields: FieldProblem[]; other: boolean } {
  if (!(error instanceof ApiError) || !error.problem.errors?.length) {
    return { fields: [], other: true };
  }
  const fields: FieldProblem[] = [];
  let other = false;
  for (const p of error.problem.errors) {
    const location = (p.location ?? "").replace(/^body\./, "");
    if (location.startsWith("spec.")) {
      fields.push({ ...p, location: location.slice("spec.".length) });
    } else {
      other = true;
    }
  }
  return { fields, other };
}

/**
 * A field's path without the places of list items, as the catalogs name
 * fields: the form asks for disks[1].sizeGB, the catalog has disks[].sizeGB.
 */
export function shape(path: string): string {
  return path.replace(/\[\d+\]/g, "[]");
}

function isConflict(error: unknown): boolean {
  return error instanceof ApiError && error.code === "core.conflict";
}

/**
 * The form of a machine's settings, as it was when the form opened: what
 * someone else changes meanwhile is said, with a way to start again from
 * the latest settings, rather than quietly undone.
 */
function SettingsForm({
  kind,
  opened,
  latest,
  onReload,
  onApplied,
}: {
  kind: Kind;
  opened: Machine;
  latest: Machine;
  onReload: () => void;
  onApplied: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const labels = useKindLabels();
  const schemas = useKindSchemas(kind.name);
  const hints = useMemo(() => formHints(kind), [kind]);
  const [problems, setProblems] = useState<FieldProblem[]>([]);
  const [error, setError] = useState<unknown>(null);
  const [refused, setRefused] = useState(false);
  const [applied, setApplied] = useState(false);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    onApplied: () => {
      setApplied(true);
      onApplied();
    },
  });
  const schema = schemas.data?.spec as JSONSchema | undefined;
  if (!schema) {
    return <Skeleton className="h-96 w-full" />;
  }
  const conflict = refused || (flow.state.step === "error" && isConflict(flow.state.error));
  const changedSince =
    !applied && (conflict || latest.revision !== opened.revision || Boolean(latest.deletedAt));
  const submit = async (spec: unknown) => {
    setError(null);
    setProblems([]);
    setOpen(true);
    try {
      await flow.preview({
        send: (options) =>
          updateResource(
            api,
            kind,
            opened.id,
            {
              spec,
              ...(opened.labels ? { labels: opened.labels } : {}),
              revision: opened.revision,
            },
            options,
          ),
      });
    } catch (e) {
      // The form shows what kept the change from planning.
      setOpen(false);
      flow.reset();
      if (isConflict(e)) {
        setRefused(true);
        void queryClient.invalidateQueries({ queryKey: resourcesKey(kind.name) });
        return;
      }
      const placed = specProblems(e);
      setProblems(placed.fields);
      if (placed.other) {
        setError(e);
      }
    }
  };
  return (
    <div className="flex flex-col gap-4">
      {changedSince ? (
        <Alert
          tone={latest.deletedAt ? "danger" : "warning"}
          title={intl.formatMessage(
            latest.deletedAt ? m("vms.settings.deletedTitle") : m("vms.settings.changedTitle"),
          )}
          actions={
            latest.deletedAt ? undefined : (
              <Button variant="outline" size="sm" onClick={onReload}>
                <RefreshCw aria-hidden="true" />
                {intl.formatMessage(m("vms.settings.reload"))}
              </Button>
            )
          }
        >
          {intl.formatMessage(
            latest.deletedAt ? m("vms.settings.deletedBody") : m("vms.settings.changedBody"),
          )}
        </Alert>
      ) : null}
      {error ? (
        <Alert tone="danger" title={intl.formatMessage(m("vms.settings.problem"))}>
          {errorMessage(intl, error)}
        </Alert>
      ) : null}
      <SchemaForm
        schema={schema}
        root={schema}
        hints={hints}
        initialValue={opened.spec}
        mode="update"
        problems={problems}
        label={(field) => fieldLabel(intl, kind.name, shape(field.path))}
        groupLabel={(name) => groupLabel(intl, kind.name, name)}
        optionLabel={(field, value) => valueLabel(intl, kind.name, shape(field.path), value)}
        submitLabel={intl.formatMessage(m("vms.settings.review"))}
        busy={flow.state.step === "previewing"}
        onSubmit={({ spec }) => void submit(spec)}
      />
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m("vms.settings.reviewTitle"), { name: opened.spec.name })}
        description={intl.formatMessage(m("vms.settings.reviewHelp"))}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </div>
  );
}

/**
 * A machine's settings, every one its kind has: its hardware, network
 * cards, cloud-init, autostart order, snapshot schedule and more, each
 * change previewed before it is made. The form opens again on the new
 * settings once a change it made is in place.
 */
export function SettingsTab({ kind, machine }: { kind: Kind; machine: Machine }) {
  const intl = useIntl();
  const allowed = usePermission();
  const kinds = useKinds();
  const schemas = useKindSchemas(kind.name);
  // The settings as the form opened them; bumped to open it again.
  const [opened, setOpened] = useState(machine);
  const [attempt, setAttempt] = useState(0);
  const [following, setFollowing] = useState(false);
  useEffect(() => {
    if (following && machine.revision !== opened.revision) {
      setFollowing(false);
      setOpened(machine);
      setAttempt((n) => n + 1);
    }
  }, [following, machine, opened.revision]);
  const may = allowed(`${kind.name}.update`) && !machine.deletedAt;
  const spec = schemas.data?.spec as JSONSchema | undefined;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("vms.settings.title"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(may ? m("vms.settings.help") : m("vms.settings.readOnly"))}
        </CardDescription>
      </CardHeader>
      <CardContent>
        {may ? (
          <SettingsForm
            key={attempt}
            kind={kind}
            opened={opened}
            latest={machine}
            onReload={() => {
              setOpened(machine);
              setAttempt((n) => n + 1);
            }}
            onApplied={() => setFollowing(true)}
          />
        ) : spec ? (
          <SchemaFields
            value={machine.spec}
            schema={spec}
            base=""
            context={{
              kind,
              kinds: kinds.data ?? [],
              root: spec,
              hints: (kind.ui.fields ?? {}) as Record<string, FieldHint>,
            }}
          />
        ) : (
          <Skeleton className="h-64 w-full" />
        )}
      </CardContent>
    </Card>
  );
}
