import { Suspense, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { CodeEditor } from "@/design/components/code-editor";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import { whenIdle } from "@/lib/idle";
import type { ResourceContext } from "@/modules/types";
import { parseCompose } from "./api";
import { ProblemAlert, ReviewDialog } from "./components";
import { messages as m } from "./messages";
import { type ComposeSummary, composeRisks, type Owner, type Risk, type StackSpec } from "./model";
import { ComposeSummaryView, preloadReadParts, RiskWarnings } from "./read-parts";

/** The edits to a stack's compose file, and the revision they started from. */
interface Edit {
  compose: string;
  revision: number;
}

/**
 * A stack's compose file in the editor: changed, checked by the panel,
 * and applied through the change preview. The editor follows the stack
 * until the person starts editing, and says so when the stack changes
 * under their edits.
 */
export default function ComposeTab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const own = kinds.data?.find((k) => k.name === kind);
  const spec = resource.spec as StackSpec;
  const [edit, setEdit] = useState<Edit | null>(null);
  const [checked, setChecked] = useState<{ of: string; summary: ComposeSummary } | null>(null);
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [accepted, setAccepted] = useState<Risk[]>([]);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({ onApplied: () => setEdit(null) });
  const compose = edit?.compose ?? spec.compose;
  const may = allowed(`${kind}.update`) && !resource.deletedAt;
  const owner: Owner =
    resource.scope.level === "server"
      ? { level: "server" }
      : { level: "account", id: resource.scope.id ?? "" };
  const summary = checked?.of === compose ? checked.summary : null;
  const known = new Set(spec.acceptRisks ?? []);
  const needed = summary ? composeRisks(summary).filter((r) => !known.has(r)) : [];
  const moved = edit !== null && edit.revision !== resource.revision;

  useEffect(() => whenIdle(preloadReadParts), []);

  const check = async (): Promise<ComposeSummary | null> => {
    preloadReadParts();
    setChecking(true);
    setError(null);
    try {
      const read = await parseCompose(api, {
        compose,
        env: spec.env ?? {},
        secretNames: spec.secretEnvNames ?? [],
        owner,
      });
      setChecked({ of: compose, summary: read });
      return read;
    } catch (err) {
      setError(err);
      return null;
    } finally {
      setChecking(false);
    }
  };

  const review = async () => {
    if (!own || !edit) {
      return;
    }
    const read = summary ?? (await check());
    if (!read) {
      return;
    }
    const risks = composeRisks(read).filter((r) => !known.has(r));
    if (risks.some((r) => !accepted.includes(r))) {
      return;
    }
    const next: StackSpec = {
      ...spec,
      compose: edit.compose,
      ...(risks.length > 0
        ? { acceptRisks: [...known, ...risks] as StackSpec["acceptRisks"] }
        : {}),
    };
    setOpen(true);
    try {
      await flow.preview({
        send: (options) =>
          updateResource(api, own, resource.id, { spec: next, revision: edit.revision }, options),
      });
    } catch (err) {
      setOpen(false);
      flow.reset();
      setError(err);
    }
  };

  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.composeTabHelp)}</p>
      {moved ? <Alert tone="warning">{intl.formatMessage(m.composeTabChanged)}</Alert> : null}
      {error ? <ProblemAlert error={error} /> : null}
      <CodeEditor
        value={compose}
        onChange={(value) =>
          setEdit((was) => ({ compose: value, revision: was?.revision ?? resource.revision }))
        }
        language="yaml"
        readOnly={!may}
        label={intl.formatMessage(m.composeFile)}
        height="24rem"
        onSave={() => void review()}
      />
      {summary ? (
        <Suspense fallback={<Skeleton className="h-24 w-full" />}>
          <ComposeSummaryView summary={summary} />
        </Suspense>
      ) : null}
      {needed.length > 0 ? (
        <Suspense fallback={<Skeleton className="h-24 w-full" />}>
          <RiskWarnings needed={needed} accepted={accepted} onChange={setAccepted} />
        </Suspense>
      ) : null}
      {may ? (
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" disabled={checking} onClick={() => void check()}>
            {intl.formatMessage(checking ? m.composeChecking : m.composeCheck)}
          </Button>
          <Button
            type="button"
            disabled={!edit || checking || flow.state.step === "previewing"}
            onClick={() => void review()}
          >
            {intl.formatMessage(m.review)}
          </Button>
          {edit ? (
            <Button type="button" variant="ghost" onClick={() => setEdit(null)}>
              {intl.formatMessage(m.composeTabUndo)}
            </Button>
          ) : (
            <span className="text-muted-foreground text-sm">
              {intl.formatMessage(m.composeTabUnchanged)}
            </span>
          )}
        </div>
      ) : null}
      <ReviewDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m.composeTabTitle, { name: spec.name })}
        flow={flow}
      />
    </div>
  );
}
