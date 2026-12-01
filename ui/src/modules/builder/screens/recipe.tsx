import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Hammer, History, Pencil, RotateCcw, Trash2 } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { useFollowJob } from "@/app/screens/jobs/follow";
import { useResourceUpdates } from "@/app/settings/live";
import { JobLog } from "@/design/components/jobs-drawer";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import type { ResourceView } from "@/modules/types";
import {
  builderKey,
  building,
  deleteRecipe,
  ownerOf,
  type Recipe,
  rebuildRecipe,
  recipeStatus,
  rollbackRecipe,
  useRecipe,
} from "../api";
import { withBuilderMessages } from "../catalog";
import { ChangeDialog, useChange } from "../change";
import { isLine, shortHash } from "../editor";
import { m } from "../messages";
import { useOwnerPath } from "../owner";
import { usePhaseLabel } from "../status";

type BuildRef = NonNullable<NonNullable<Recipe["status"]>["active"]>;

/** One recipe: the build in use and the one before, the latest build with its live log, and what it asks for. */
function RecipeScreen() {
  const intl = useIntl();
  const { recipeId } = useParams({ strict: false }) as { recipeId: string };
  const recipe = useRecipe(recipeId);
  useResourceUpdates(["builder.recipe"], [builderKey]);
  const r = recipe.data;
  const title = r
    ? intl.formatMessage(m("builder.recipe.name"), {
        runtime: intl.formatMessage(m(`builder.runtime.${r.spec.runtime}`)),
        version: r.spec.version,
      })
    : undefined;
  usePageTitle(title);
  useShowOnScreen(r ? { kind: "builder.recipe", resource: r as unknown as ResourceView } : null);
  if (!r) {
    return recipe.isError ? (
      <ErrorState
        headingLevel={1}
        title={intl.formatMessage(m("builder.recipe.failed"))}
        error={recipe.error}
        onRetry={() => void recipe.refetch()}
      />
    ) : (
      <div className="mx-auto flex max-w-5xl flex-col gap-3" aria-busy="true">
        <Skeleton className="h-10 w-72" />
        <Skeleton className="h-48" />
      </div>
    );
  }
  return <Detail recipe={r} title={title ?? r.id} />;
}

function Detail({ recipe: r, title }: { recipe: Recipe; title: string }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const phase = usePhaseLabel();
  const change = useChange();
  const removal = useChange({ onApplied: () => void navigate({ to: "/builder" }) });
  const tabs = useDetailTabs("builder.recipe");
  const st = r.status;
  const owner = ownerOf(r);
  const ownerPath = useOwnerPath(owner);
  // What a recipe made for another resource builds is that resource's to
  // choose; its next change would put back anything changed here, and the
  // recipe goes when that resource lets it go.
  const mayChange = allowed("builder.recipe.update") && !owner;
  const mayDelete = allowed("builder.recipe.delete") && !owner;
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("builder.recipe.kind"))}
          </p>
          <h1 className="flex flex-wrap items-center gap-2 font-semibold text-2xl">
            {title}
            {st?.endOfLife ? (
              <Badge variant="warning">{intl.formatMessage(m("builder.recipe.eol"))}</Badge>
            ) : null}
          </h1>
          {isLine(r.spec.version) && st?.version ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("builder.recipe.follows"), {
                line: r.spec.version,
                version: st.version,
              })}
            </p>
          ) : null}
          <StatusDot
            status={recipeStatus(r)}
            label={
              building(r) ? intl.formatMessage(m("builder.recipe.building")) : phase(st?.phase)
            }
          />
        </div>
        <div className="flex flex-wrap gap-2">
          {mayChange ? (
            <Button asChild>
              <Link to={`/builder/recipes/${r.id}/edit`}>
                <Pencil aria-hidden="true" />
                {intl.formatMessage(m("builder.recipe.edit"))}
              </Link>
            </Button>
          ) : null}
          {allowed("builder.recipe.rebuild") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              busy={change.busy}
              onClick={() => void change.preview(rebuildRecipe(api, r.id))}
            >
              <Hammer aria-hidden="true" />
              {intl.formatMessage(m("builder.recipe.rebuild"))}
            </Button>
          ) : null}
          {mayDelete ? (
            <Button
              variant="outline"
              busy={removal.busy}
              onClick={() => void removal.preview(deleteRecipe(api, r.id))}
            >
              <Trash2 aria-hidden="true" />
              {intl.formatMessage(m("builder.recipe.delete"))}
            </Button>
          ) : null}
        </div>
      </header>
      {owner ? (
        <Alert tone="info" title={intl.formatMessage(m("builder.recipe.owned"), { owner })}>
          <p>{intl.formatMessage(m("builder.recipe.ownedHelp"))}</p>
          {ownerPath ? (
            <Link to={ownerPath} className="text-primary underline-offset-4 hover:underline">
              {intl.formatMessage(m("builder.recipe.ownerLink"), { owner })}
            </Link>
          ) : null}
        </Alert>
      ) : null}
      {st?.message && st.phase !== "ready" ? (
        <Alert
          tone={st.phase === "failed" ? "danger" : st.phase === "degraded" ? "warning" : "info"}
          title={phase(st.phase)}
        >
          {codedText(intl, st)}
        </Alert>
      ) : null}
      {st?.endOfLife ? (
        <Alert tone="warning" title={intl.formatMessage(m("builder.form.eolTitle"))}>
          {intl.formatMessage(m("builder.recipe.eolBody"))}
        </Alert>
      ) : null}
      <Tabs defaultValue="build">
        <TabsList>
          <TabsTrigger value="build">
            {intl.formatMessage(m("builder.recipe.tabBuild"))}
          </TabsTrigger>
          <TabsTrigger value="recipe">
            {intl.formatMessage(m("builder.recipe.tabRecipe"))}
          </TabsTrigger>
          {tabs.map((tab) => (
            <TabsTrigger key={tab.key} value={tab.key}>
              {intl.formatMessage(tab.title)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="build" className="flex flex-col gap-6">
          <div className="grid gap-6 md:grid-cols-2">
            <BuildCard
              title={intl.formatMessage(m("builder.recipe.active"))}
              build={st?.active}
              empty={intl.formatMessage(m("builder.recipe.noActive"))}
            />
            <BuildCard
              title={intl.formatMessage(m("builder.recipe.previous"))}
              build={st?.previous}
              empty={intl.formatMessage(m("builder.recipe.noPrevious"))}
              action={
                st?.previous && allowed("builder.recipe.rollback") ? (
                  <Button
                    aria-haspopup="dialog"
                    variant="outline"
                    size="sm"
                    busy={change.busy}
                    onClick={() => void change.preview(rollbackRecipe(api, r.id))}
                  >
                    <RotateCcw aria-hidden="true" />
                    {intl.formatMessage(m("builder.recipe.rollback"))}
                  </Button>
                ) : null
              }
            />
          </div>
          {st?.switchFailed ? (
            <Alert
              tone={st.switchFailed.switchedBack ? "warning" : "danger"}
              title={intl.formatMessage(
                m(
                  st.switchFailed.switchedBack
                    ? "builder.recipe.switchFailed"
                    : "builder.recipe.switchStuck",
                ),
              )}
            >
              {codedText(intl, st.switchFailed)}
            </Alert>
          ) : null}
          <LatestBuild recipe={r} />
        </TabsContent>
        <TabsContent value="recipe">
          <RecipeCard recipe={r} />
        </TabsContent>
        {tabs.map((tab) => (
          <TabsContent key={tab.key} value={tab.key}>
            <DetailTabContent
              tab={tab}
              context={{ kind: "builder.recipe", resource: r as unknown as ResourceView }}
            />
          </TabsContent>
        ))}
      </Tabs>
      <ChangeDialog change={change} />
      <ChangeDialog change={removal} />
    </div>
  );
}

function Row({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="contents">
      <dt className="font-medium text-muted-foreground text-sm">{term}</dt>
      <dd className="min-w-0 break-words text-sm">{children}</dd>
    </div>
  );
}

const sources = {
  prebuilt: m("builder.source.prebuilt"),
  local: m("builder.source.local"),
  cache: m("builder.source.cache"),
} as const;

/** A build in use, or the one before. */
function BuildCard({
  title,
  build,
  empty,
  action,
}: {
  title: string;
  build: BuildRef | undefined;
  empty: string;
  action?: ReactNode;
}) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {build ? (
          <dl className="grid gap-x-4 gap-y-2 sm:grid-cols-[minmax(7rem,auto)_1fr]">
            <Row term={intl.formatMessage(m("builder.recipe.hash"))}>
              <code className="font-mono text-xs" translate="no">
                {shortHash(build.hash)}
              </code>
            </Row>
            <Row term={intl.formatMessage(m("builder.recipe.path"))}>
              <code className="break-all font-mono text-xs" translate="no">
                {build.path}
              </code>
            </Row>
            {build.source ? (
              <Row term={intl.formatMessage(m("builder.recipe.source"))}>
                {intl.formatMessage(sources[build.source])}
              </Row>
            ) : null}
            {build.size ? (
              <Row term={intl.formatMessage(m("builder.recipe.size"))}>{f.bytes(build.size)}</Row>
            ) : null}
            {build.since ? (
              <Row term={intl.formatMessage(m("builder.recipe.since"))}>
                {f.relative(new Date(build.since))}
              </Row>
            ) : null}
          </dl>
        ) : (
          <p className="text-muted-foreground text-sm">{empty}</p>
        )}
        {action ? <div>{action}</div> : null}
      </CardContent>
    </Card>
  );
}

/** The latest build, with its log, live while it runs. */
function LatestBuild({ recipe }: { recipe: Recipe }) {
  const intl = useIntl();
  const f = useFormat();
  const b = recipe.status?.build;
  const followed = useFollowJob(b?.job || undefined);
  if (!b) {
    return null;
  }
  return (
    <Card aria-labelledby="builder-latest-build">
      <CardHeader>
        <CardTitle id="builder-latest-build" className="flex items-center gap-2">
          <History className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("builder.recipe.latest"))}
        </CardTitle>
        <CardDescription className="flex flex-wrap gap-x-2">
          <span>{intl.formatMessage(m("builder.recipe.latestState"), { state: b.state })}</span>
          {b.finished ? <span>{f.relative(new Date(b.finished))}</span> : null}
          {b.source === "local" && b.root ? (
            <span>{intl.formatMessage(m("builder.recipe.latestRoot"), { root: b.root })}</span>
          ) : null}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {b.state === "failed" && b.message ? (
          <Alert tone="danger" title={intl.formatMessage(m("builder.recipe.buildFailed"))}>
            {codedText(intl, b)}
          </Alert>
        ) : null}
        {b.job ? (
          <>
            <JobLog
              lines={followed.lines}
              loading={followed.loading}
              label={intl.formatMessage(m("builder.recipe.log"))}
            />
            <Link
              to={`/jobs/${b.job}`}
              className="text-primary text-sm underline-offset-4 hover:underline"
            >
              {intl.formatMessage(m("builder.recipe.openJob"))}
            </Link>
          </>
        ) : (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(
              b.state === "waiting" ? m("builder.recipe.waitingLog") : m("builder.recipe.noLog"),
            )}
          </p>
        )}
      </CardContent>
    </Card>
  );
}

/** What the recipe asks for. */
function RecipeCard({ recipe: r }: { recipe: Recipe }) {
  const intl = useIntl();
  const none = intl.formatMessage(m("builder.recipe.none"));
  const ini = Object.entries(r.spec.ini ?? {});
  return (
    <Card>
      <CardContent className="pt-6">
        <dl className="grid gap-x-4 gap-y-3 sm:grid-cols-[minmax(9rem,auto)_1fr]">
          <Row term={intl.formatMessage(m("builder.recipe.fullHash"))}>
            <code className="break-all font-mono text-xs" translate="no">
              {r.status?.hash ?? ""}
            </code>
          </Row>
          <Row term={intl.formatMessage(m("builder.builds.extensions"))}>
            <span translate="no" className="font-mono text-xs">
              {(r.spec.extensions ?? [])
                .map((e) => (e.version ? `${e.name} ${e.version}` : e.name))
                .join(", ") || none}
            </span>
          </Row>
          <Row term={intl.formatMessage(m("builder.form.flags"))}>
            <span translate="no">{(r.spec.flags ?? []).join(", ") || none}</span>
          </Row>
          <Row term={intl.formatMessage(m("builder.form.ini"))}>
            {ini.length > 0 ? (
              <ul className="font-mono text-xs" translate="no">
                {ini.map(([k, v]) => (
                  <li key={k}>
                    {k} = {v}
                  </li>
                ))}
              </ul>
            ) : (
              none
            )}
          </Row>
          <Row term={intl.formatMessage(m("builder.recipe.restart"))}>
            <span translate="no">{(r.spec.restart ?? []).join(", ") || none}</span>
          </Row>
          <Row term={intl.formatMessage(m("builder.recipe.checks"))}>
            {(r.spec.checks ?? []).map((c) => c.name).join(", ") || none}
          </Row>
          <Row term={intl.formatMessage(m("builder.recipe.link"))}>
            <code className="break-all font-mono text-xs" translate="no">
              {r.status?.link ?? ""}
            </code>
          </Row>
        </dl>
      </CardContent>
    </Card>
  );
}

export default withBuilderMessages(RecipeScreen);
