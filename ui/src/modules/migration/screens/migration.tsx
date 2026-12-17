import { useParams } from "@tanstack/react-router";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenSkeleton } from "@/app/screens/catalog";
import type { Kind } from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { toast } from "@/design/components/ui/toaster";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { retryJob } from "@/lib/api/operations";
import { errorMessage } from "@/lib/errors";
import {
  accountsWaiting,
  actionPermission,
  asMigration,
  bringsAccounts,
  failedImport,
  importAccounts,
  importPermission,
  isMapped,
  list,
  type Migration,
  type Next,
  nextAction,
  nextStep,
  useSources,
  whereFrom,
} from "../api";
import { type Change, useChange } from "../change";
import { m } from "../m";
import { MigrationScreen, StageBadge, useWork } from "../shared";
import { ArchivePanel, useArchiveUpload } from "./archive";
import { MappingPanel } from "./mapping";
import { CopiesPanel, PreviewsPanel } from "./panels";
import { PlanPanel } from "./plan";
import { SwitchPanel } from "./switch";

const steps = [
  { id: "source", words: m("migration.steps.source"), stages: ["new"] },
  { id: "scan", words: m("migration.steps.scan"), stages: ["scanned", "rolled_back"] },
  { id: "copy", words: m("migration.steps.copy"), stages: ["synced"] },
  { id: "import", words: m("migration.steps.import"), stages: ["imported"] },
  { id: "switch", words: m("migration.steps.switch"), stages: ["cutover"] },
  { id: "finish", words: m("migration.steps.finish"), stages: ["finished"] },
] as const;

const nextWords = {
  scan: m("migration.next.scan"),
  map: m("migration.next.map"),
  sync: m("migration.next.sync"),
  import: m("migration.next.import"),
  retry: m("migration.next.retry"),
  prepare: m("migration.next.prepare"),
  cutover: m("migration.next.cutover"),
  finish: m("migration.next.finish"),
} as const;

/**
 * What the next step is called: an import with no accounts waiting brings
 * the source's own items alone, such as a home server's shares and apps.
 */
function nextName(next: Exclude<Next, null>, mig: Migration) {
  return next === "import" && !accountsWaiting(mig.status)
    ? m("migration.next.importItems")
    : nextWords[next];
}

/** The permission each next step takes. */
function nextPermission(next: Exclude<Next, null>): string {
  switch (next) {
    case "map":
    case "import":
    case "retry":
      return importPermission;
    default:
      return actionPermission(nextAction[next]);
  }
}

/** The steps of a migration, the one it is at marked; only accounts' domains are switched. */
function Steps({ mig, accounts }: { mig: Migration; accounts: boolean }) {
  const intl = useIntl();
  const stage = mig.status?.stage ?? "new";
  const shown = steps.filter((s) => accounts || s.id !== "switch");
  const at = shown.findIndex((s) => (s.stages as readonly string[]).includes(stage));
  return (
    <nav aria-label={intl.formatMessage(m("migration.steps.label"))}>
      <ol className="flex flex-wrap gap-2">
        {shown.map((s, i) => (
          <li
            key={s.id}
            aria-current={i === at ? "step" : undefined}
            className={
              i === at
                ? "rounded-full border border-primary px-3 py-1 font-medium text-sm"
                : i < at
                  ? "rounded-full border border-border px-3 py-1 text-sm"
                  : "rounded-full border border-border border-dashed px-3 py-1 text-muted-foreground text-sm"
            }
          >
            {intl.formatMessage(s.words)}
          </li>
        ))}
      </ol>
    </nav>
  );
}

function runNext(
  next: Next,
  mig: Migration,
  kind: Kind,
  change: Change,
  intl: ReturnType<typeof useIntl>,
  api: ReturnType<typeof useApi>,
  showMapping: () => void,
  tryAgain: () => void,
) {
  if (next === null) {
    return;
  }
  const title = intl.formatMessage(nextName(next, mig));
  switch (next) {
    case "map":
      showMapping();
      return;
    case "retry":
      tryAgain();
      return;
    case "import":
      change.start({ title, secrets: true }, (options) => importAccounts(api, mig.id, options));
      return;
    case "cutover":
      change.action({ title }, kind, mig, "cutover", { finalSync: true });
      return;
    default:
      change.action({ title }, kind, mig, nextAction[next]);
  }
}

/**
 * Tries the import that stopped part way again, from where it stopped. Its
 * job runs once more, as a new one, which the migration then names.
 */
function useTryAgain(mig: Migration | undefined) {
  const intl = useIntl();
  const api = useApi();
  const [retried, setRetried] = useState<string | undefined>(undefined);
  const job = failedImport(mig?.status)?.job;
  const tryAgain = () => {
    if (!job) {
      return;
    }
    setRetried(job);
    retryJob(api, job).catch((error: unknown) => {
      setRetried(undefined);
      toast.error(errorMessage(intl, error));
    });
  };
  return { trying: job !== undefined && retried === job, tryAgain };
}

function Detail({ kind }: { kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const may = usePermission();
  const { migrationId } = useParams({ strict: false }) as { migrationId?: string };
  const loaded = useResource(kind, migrationId);
  const sources = useSources();
  const change = useChange();
  const work = useWork();
  const [tab, setTab] = useState("plan");
  const mig = loaded.data ? asMigration(loaded.data) : undefined;
  const archive = mig?.spec.settings.upload;
  const stage = mig?.status?.stage ?? "new";
  // A source read from an uploaded archive is scanned once it is all
  // here, as the server has it now.
  const upload = useArchiveUpload(mig?.id ?? "", archive !== undefined && stage !== "finished");
  const { trying, tryAgain } = useTryAgain(mig);
  usePageTitle(mig?.spec.name);
  useShowOnScreen({ kind: kind.name, ...(loaded.data ? { resource: loaded.data } : {}) });
  if (loaded.isPending) {
    return <ScreenSkeleton />;
  }
  if (!mig) {
    return (
      <ErrorState
        title={intl.formatMessage(m("migration.detail.loadFailed"))}
        error={loaded.error}
        headingLevel={1}
        onRetry={() => void loaded.refetch()}
      />
    );
  }
  const mapped = isMapped(mig, sources.data?.sources);
  const next = nextStep(mig, mapped);
  const accounts = bringsAccounts(mig, mapped);
  const kept = list(mig.status?.adopted).length > 0 ? "yes" : "no";
  const finish = {
    title: intl.formatMessage(m("migration.detail.finish")),
    description: accounts
      ? intl.formatMessage(m("migration.detail.finishDescription"))
      : intl.formatMessage(m("migration.detail.finishItems"), { kept }),
  };
  const running = work(mig);
  // Settings and imports take update; each action takes its own.
  const canChange = may(importPermission);
  const can = (action: string) => may(actionPermission(action));
  const imported = list(mig.status?.imports).some((r) => r.state !== "rolled_back");
  const uploading =
    archive !== undefined && (upload.data?.complete ?? mig.status?.upload?.complete) !== true;
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-2">
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="font-semibold text-2xl">{mig.spec.name}</h1>
            <StageBadge stage={mig.status?.stage} />
          </div>
          <p className="text-muted-foreground">
            {joinDetails(intl, [
              intl.formatMessage(m("migration.detail.from"), { host: whereFrom(mig.spec) }),
              running,
            ])}
          </p>
        </div>
        {next && may(nextPermission(next)) ? (
          <Button
            disabled={running !== null || trying || change.busy || (next === "scan" && uploading)}
            onClick={() =>
              next === "finish"
                ? change.action(finish, kind, mig, "finish")
                : runNext(next, mig, kind, change, intl, api, () => setTab("mapping"), tryAgain)
            }
          >
            {intl.formatMessage(nextName(next, mig))}
          </Button>
        ) : null}
      </header>
      <Steps mig={mig} accounts={accounts} />
      {mig.status?.failed ? (
        <Alert tone="danger">
          {intl.formatMessage(m("migration.detail.failed"), { error: mig.status.failed })}
        </Alert>
      ) : null}
      {stage !== "finished" ? (
        <div className="flex flex-wrap gap-2">
          {!imported && stage !== "new" && can("scan") ? (
            <Button
              variant="outline"
              size="sm"
              disabled={running !== null}
              onClick={() =>
                change.action(
                  { title: intl.formatMessage(m("migration.detail.rescan")) },
                  kind,
                  mig,
                  "scan",
                )
              }
            >
              {intl.formatMessage(m("migration.detail.rescan"))}
            </Button>
          ) : null}
          {list(mig.status?.transfers).length > 0 && can("sync") ? (
            <Button
              variant="outline"
              size="sm"
              disabled={running !== null}
              onClick={() =>
                change.action(
                  { title: intl.formatMessage(m("migration.detail.copyAgain")) },
                  kind,
                  mig,
                  "sync",
                )
              }
            >
              {intl.formatMessage(m("migration.detail.copyAgain"))}
            </Button>
          ) : null}
          {next !== "finish" && stage !== "new" && can("finish") ? (
            <Button
              variant="outline"
              size="sm"
              disabled={running !== null}
              onClick={() => change.action(finish, kind, mig, "finish")}
            >
              {intl.formatMessage(m("migration.detail.finish"))}
            </Button>
          ) : null}
          {imported && can("rollback") ? (
            <Button
              variant="destructive"
              size="sm"
              disabled={running !== null}
              onClick={() =>
                change.action(
                  {
                    title: intl.formatMessage(m("migration.detail.rollback")),
                    description: accounts
                      ? intl.formatMessage(m("migration.detail.rollbackConfirm"))
                      : intl.formatMessage(m("migration.detail.rollbackItems"), { kept }),
                    confirmText: mig.spec.name,
                  },
                  kind,
                  mig,
                  "rollback",
                )
              }
            >
              {intl.formatMessage(m("migration.detail.rollback"))}
            </Button>
          ) : null}
        </div>
      ) : null}
      {archive && stage !== "finished" ? (
        <ArchivePanel mig={mig} kind={kind} editable={canChange} />
      ) : null}
      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="plan">
            {intl.formatMessage(m("migration.detail.tabs.plan"))}
          </TabsTrigger>
          {mapped ? (
            <TabsTrigger value="mapping">
              {intl.formatMessage(m("migration.detail.tabs.mapping"))}
            </TabsTrigger>
          ) : null}
          <TabsTrigger value="copies">
            {intl.formatMessage(m("migration.detail.tabs.copies"))}
          </TabsTrigger>
          {accounts ? (
            <>
              <TabsTrigger value="previews">
                {intl.formatMessage(m("migration.detail.tabs.previews"))}
              </TabsTrigger>
              <TabsTrigger value="switch">
                {intl.formatMessage(m("migration.detail.tabs.switch"))}
              </TabsTrigger>
            </>
          ) : null}
        </TabsList>
        <TabsContent value="plan">
          <PlanPanel mig={mig} kind={kind} change={change} editable={canChange} />
        </TabsContent>
        {mapped ? (
          <TabsContent value="mapping">
            <MappingPanel mig={mig} kind={kind} change={change} editable={canChange} />
          </TabsContent>
        ) : null}
        <TabsContent value="copies">
          <CopiesPanel mig={mig} kind={kind} change={change} editable={canChange} />
        </TabsContent>
        {accounts ? (
          <>
            <TabsContent value="previews">
              <PreviewsPanel mig={mig} />
            </TabsContent>
            <TabsContent value="switch">
              <SwitchPanel mig={mig} kind={kind} change={change} editable={canChange} />
            </TabsContent>
          </>
        ) : null}
      </Tabs>
      {change.dialog}
    </div>
  );
}

export default function MigrationDetailScreen() {
  return <MigrationScreen>{(kind) => <Detail kind={kind} />}</MigrationScreen>;
}
