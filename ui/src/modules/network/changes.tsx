import { type ReactNode, useCallback, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import {
  createResource,
  deleteResource,
  runAction,
  updateResource,
} from "@/app/screens/resources/api";
import {
  actionSummary,
  actionTitle,
  fieldLabel,
  formHints,
  groupLabel,
  type Kind,
  kindDescription,
  kindNoun,
  type Resource,
  resourceTitle,
  sensitivePaths,
  useKindSchemas,
  valueLabel,
} from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { type FormResult, SchemaForm } from "@/design/components/schema-form";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import { m } from "./text";

type FieldProblem = NonNullable<Problem["errors"]>[number];

/** A change made from the network screens, which preview it before it applies. */
export type Task =
  /** New settings for a resource, or a new resource, starting from initial. */
  | { type: "edit"; kind: Kind; resource?: Resource; initial?: unknown }
  /** One of a kind's actions; with input, it goes straight to its preview. */
  | { type: "action"; kind: Kind; resource: Resource; action: string; input?: unknown }
  | { type: "delete"; kind: Kind; resource: Resource };

/**
 * The problems the panel found with fields of a form, located as the form
 * has them: spec.address and secrets.token become address and token, and
 * an action's input.address becomes address.
 */
function fieldProblems(error: unknown): FieldProblem[] {
  if (!(error instanceof ApiError)) {
    return [];
  }
  const out: FieldProblem[] = [];
  for (const p of error.problem.errors ?? []) {
    const location = (p.location ?? "").replace(/^body\./, "");
    const field = /^(?:spec|secrets|input)\.(.+)$/.exec(location)?.[1];
    if (field) {
      out.push({ ...p, location: field });
    }
  }
  return out;
}

/**
 * Makes the network screens' changes where they are, so the countdown of
 * a change waiting to be kept shows on the same screen: a form for the
 * spec or an action's input when one is needed, then the change's
 * preview, then applying it.
 */
export function useNetworkChanges(): { start: (task: Task) => void; dialog: ReactNode } {
  const intl = useIntl();
  const api = useApi();
  const labels = useKindLabels();
  const flow = useChangeFlow();
  const [task, setTask] = useState<Task | null>(null);
  const [problems, setProblems] = useState<FieldProblem[]>([]);
  // What the form was last given, which it starts from again after a refusal.
  const [given, setGiven] = useState<unknown>(undefined);
  const schemas = useKindSchemas(task?.kind.name);
  const hints = useMemo(() => (task ? formHints(task.kind) : undefined), [task]);

  const preview = useCallback(
    (request: ChangeRequest) => {
      flow.preview(request).catch((error: unknown) => {
        // Problems with fields show under them; anything else in the dialog.
        const fields = fieldProblems(error);
        if (fields.length > 0) {
          setProblems(fields);
          flow.reset();
        }
      });
    },
    [flow],
  );

  const start = useCallback(
    (next: Task) => {
      setTask(next);
      setProblems([]);
      setGiven(undefined);
      flow.reset();
      if (next.type === "delete") {
        preview({
          send: (options) =>
            deleteResource(api, next.kind, next.resource.id, next.resource.revision, options),
        });
      } else if (next.type === "action") {
        const action = next.kind.actions?.find((a) => a.name === next.action);
        if (next.input !== undefined || !action?.hasInput) {
          preview({
            send: (options) =>
              runAction(api, next.kind, next.resource.id, next.action, next.input, options),
          });
        }
      }
    },
    [api, flow, preview],
  );

  if (!task) {
    return { start, dialog: null };
  }
  const close = () => setTask(null);
  const { kind } = task;
  const action =
    task.type === "action" ? kind.actions?.find((a) => a.name === task.action) : undefined;
  if (task.type === "action" && !action) {
    return { start, dialog: null };
  }
  let title: string;
  let description: string;
  let form: ReactNode;
  if (task.type === "edit") {
    const { resource } = task;
    title = resource
      ? intl.formatMessage(m("network.change.edit"), { name: resourceTitle(kind, resource) })
      : intl.formatMessage(m("network.change.create"), { kind: kindNoun(intl, kind) });
    description = kindDescription(intl, kind);
    const schema = schemas.data?.spec as JSONSchema | undefined;
    const secretFields = sensitivePaths(kind);
    const submit = ({ spec, secrets }: FormResult) => {
      setGiven(spec);
      setProblems([]);
      const kept = Object.fromEntries(
        Object.entries(secrets).filter(([path]) => secretFields.includes(path)),
      );
      const carriesSecrets = Object.keys(kept).length > 0;
      preview({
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
                  ...(resource.labels ? { labels: resource.labels } : {}),
                  ...(carriesSecrets ? { secrets: kept } : {}),
                },
                options,
              )
            : createResource(
                api,
                kind,
                { spec, ...(carriesSecrets ? { secrets: kept } : {}) },
                options,
              ),
      });
    };
    form = schema ? (
      <SchemaForm
        schema={schema}
        root={schema}
        {...(hints ? { hints } : {})}
        initialValue={given ?? resource?.spec ?? task.initial}
        mode={resource ? "update" : "create"}
        problems={problems}
        label={(field) => fieldLabel(intl, kind.name, field.path)}
        groupLabel={(name) => groupLabel(intl, kind.name, name)}
        optionLabel={(field, value) => valueLabel(intl, kind.name, field.path, value)}
        submitLabel={intl.formatMessage(m("network.change.review"))}
        busy={flow.state.step === "previewing"}
        onSubmit={submit}
        onCancel={close}
      />
    ) : (
      <Skeleton className="h-64 w-full" />
    );
  } else if (task.type === "action" && action) {
    title = actionTitle(intl, kind, action);
    description = actionSummary(intl, kind, action);
    const schema = schemas.data?.inputs?.[action.name] as JSONSchema | undefined;
    const { resource } = task;
    form =
      task.input === undefined && action.hasInput ? (
        schema ? (
          <SchemaForm
            schema={schema}
            {...(given === undefined ? {} : { initialValue: given })}
            problems={problems}
            submitLabel={intl.formatMessage(m("network.change.review"))}
            busy={flow.state.step === "previewing"}
            onSubmit={({ spec: input }) => {
              setGiven(input);
              setProblems([]);
              preview({
                send: (options) => runAction(api, kind, resource.id, action.name, input, options),
              });
            }}
            onCancel={close}
          />
        ) : (
          <Skeleton className="h-32 w-full" />
        )
      ) : undefined;
  } else {
    title = intl.formatMessage(m("network.change.delete"), {
      name: resourceTitle(kind, task.resource),
    });
    description = intl.formatMessage(m("network.change.delete_help"));
  }
  const dialog = (
    <ChangeDialog
      open
      onOpenChange={(open) => {
        if (!open) {
          close();
        }
      }}
      title={title}
      description={description}
      flow={flow}
      form={form}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  );
  return { start, dialog };
}
