import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { formMessages } from "@/app/screens/messages";
import { createResource, updateResource } from "@/app/screens/resources/api";
import {
  fieldLabel,
  formHints,
  groupLabel,
  type Resource,
  sensitivePaths,
  useKindSchemas,
  valueLabel,
} from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { SchemaForm } from "@/design/components/schema-form";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import type { JSONSchema } from "@/lib/schema";
import { useKind } from "./parts";

type FieldProblem = NonNullable<Problem["errors"]>[number];

/** The server's problems with a change's spec and secrets, as the form shows them. */
function specProblems(error: unknown): FieldProblem[] | null {
  if (!(error instanceof ApiError) || !error.problem.errors?.length) {
    return null;
  }
  const out: FieldProblem[] = [];
  for (const p of error.problem.errors) {
    const location = (p.location ?? "").replace(/^body\./, "");
    if (location.startsWith("spec.")) {
      out.push({ ...p, location: location.slice("spec.".length) });
    } else if (location.startsWith("secrets.")) {
      out.push({ ...p, location: location.slice("secrets.".length) });
    } else {
      return null;
    }
  }
  return out;
}

/**
 * The settings of one of the server's mail resources, as the form its
 * kind's schema makes, every change previewed before it applies. Without
 * a resource it makes the kind's one, as setting webmail up does.
 */
export function SettingsForm({
  kind: kindName,
  resource,
  title,
  submitLabel,
}: {
  kind: string;
  resource?: Resource;
  /** What the change is called in its preview. */
  title: string;
  submitLabel?: string;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const labels = useKindLabels();
  const kind = useKind(kindName);
  const schemas = useKindSchemas(kindName);
  const [open, setOpen] = useState(false);
  const [problems, setProblems] = useState<FieldProblem[]>([]);
  const [error, setError] = useState<unknown>(null);
  const flow = useChangeFlow({
    onApplied: () => void queryClient.invalidateQueries({ queryKey: ["mail"] }),
  });
  const schema = schemas.data?.spec as JSONSchema | undefined;
  if (!kind || !schema) {
    return <Skeleton className="h-64 w-full" />;
  }
  const secretFields = sensitivePaths(kind);
  return (
    <div className="flex flex-col gap-4">
      {error ? (
        <Alert tone="danger" title={intl.formatMessage(formMessages.problem)}>
          {errorMessage(intl, error)}
        </Alert>
      ) : null}
      <SchemaForm
        key={resource?.revision ?? "new"}
        schema={schema}
        root={schema}
        hints={formHints(kind)}
        {...(resource ? { initialValue: resource.spec } : {})}
        mode={resource ? "update" : "create"}
        problems={problems}
        label={(field) => fieldLabel(intl, kind.name, field.path)}
        groupLabel={(name) => groupLabel(intl, kind.name, name)}
        optionLabel={(field, value) => valueLabel(intl, kind.name, field.path, value)}
        submitLabel={submitLabel ?? intl.formatMessage(formMessages.review)}
        busy={flow.state.step === "previewing"}
        onSubmit={({ spec, secrets }) => {
          setError(null);
          setProblems([]);
          const kept = Object.fromEntries(
            Object.entries(secrets).filter(([path]) => secretFields.includes(path)),
          );
          const carriesSecrets = Object.keys(kept).length > 0;
          setOpen(true);
          flow
            .preview({
              carriesSecrets,
              send: (options) =>
                resource
                  ? updateResource(
                      api,
                      kind,
                      resource.id,
                      {
                        spec,
                        revision: resource.revision,
                        ...(carriesSecrets ? { secrets: kept } : {}),
                      },
                      options,
                    )
                  : createResource(
                      api,
                      kind,
                      {
                        spec,
                        scope: { level: "server" },
                        ...(carriesSecrets ? { secrets: kept } : {}),
                      },
                      options,
                    ),
            })
            .catch((e: unknown) => {
              // The form shows what kept the change from planning.
              setOpen(false);
              flow.reset();
              const placed = specProblems(e);
              if (placed) {
                setProblems(placed);
              } else {
                setError(e);
              }
            });
        }}
      />
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={title}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </div>
  );
}
