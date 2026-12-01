import {
  ExternalLink,
  FileArchive,
  GitBranch,
  GitCommitHorizontal,
  KeyRound,
  RefreshCw,
  Trash2,
  Undo2,
  Webhook,
} from "lucide-react";
import { type ChangeEvent, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction } from "@/app/screens/resources/api";
import { type Kind, phaseOf, type Resource } from "@/app/screens/resources/kinds";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge } from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { joinDetails } from "@/design/words";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { type Preview, releasesOf, type Site, usePreviews, useSiteLogs } from "../api";
import { m } from "../messages";
import { Fact, phaseStatus, Section } from "../parts";

/** The site's releases, going back to one, and how deploys reach it. */
export function Deploys({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const format = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const releases = releasesOf(site.status);
  const [logOf, setLogOf] = useState<string | undefined>(releases[0]?.id);
  const type = site.spec.source?.type ?? "direct";
  if (type === "direct") {
    return (
      <EmptyState
        icon={GitCommitHorizontal}
        title={intl.formatMessage(m("web.deploys.direct"))}
        description={intl.formatMessage(m("web.deploys.directHelp"))}
      />
    );
  }
  const mayDeploy = allowed(`${kind.name}.deploy`);
  const rollback = (release: string) =>
    void flow.preview((dryRun) =>
      runAction(api, kind, site.id, "rollback", { release }, { dryRun }),
    );
  return (
    <div className="flex flex-col gap-8">
      {type === "upload" && mayDeploy ? <Upload site={site} kind={kind} /> : null}
      {type === "git" ? <GitSetup site={site} /> : null}
      {type === "git" ? <Previews site={site} /> : null}
      {type === "archive" ? <AppRelease site={site} /> : null}

      <Section
        title={intl.formatMessage(m("web.deploys.releases"))}
        description={intl.formatMessage(m("web.deploys.releasesHelp"), {
          keep: site.spec.source?.keep || 5,
        })}
      >
        {releases.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.deploys.none"))}
          </p>
        ) : (
          <ol className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {releases.map((r) => (
              <li key={r.id} className="flex flex-wrap items-center gap-3 p-3">
                <span className="w-12 font-medium font-mono text-sm">{r.id}</span>
                <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="truncate text-sm">
                    {r.message ||
                      intl.formatMessage(m("web.deploys.from"), {
                        source: r.source ?? "",
                        ref: r.ref ?? "",
                      })}
                  </span>
                  <span className="text-muted-foreground text-xs">
                    {joinDetails(intl, [
                      r.author,
                      r.commit?.slice(0, 7),
                      r.createdAt ? format.relative(new Date(r.createdAt)) : undefined,
                    ])}
                  </span>
                </span>
                {r.live ? (
                  <Badge variant="success">{intl.formatMessage(m("web.deploys.live"))}</Badge>
                ) : r.ready ? null : (
                  <Badge variant="danger">{intl.formatMessage(m("web.deploys.failed"))}</Badge>
                )}
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setLogOf(r.id)}
                  aria-pressed={logOf === r.id}
                >
                  {intl.formatMessage(m("web.deploys.showLog"))}
                </Button>
                {r.ready && !r.live && mayDeploy ? (
                  <Button variant="outline" size="sm" onClick={() => rollback(r.id)}>
                    <Undo2 aria-hidden="true" />
                    {intl.formatMessage(m("web.deploys.rollback"))}
                  </Button>
                ) : null}
              </li>
            ))}
          </ol>
        )}
      </Section>
      {logOf ? <DeployLog site={site} release={logOf} /> : null}
      <ChangeDialog flow={flow} />
    </div>
  );
}

/** What a release's build and hooks printed. */
function DeployLog({ site, release }: { site: Site; release: string }) {
  const intl = useIntl();
  const logs = useSiteLogs(site.id, "deploy", "", release);
  const lines = logs.data?.lines ?? [];
  return (
    <Section title={intl.formatMessage(m("web.deploys.log"), { release })}>
      <pre className="max-h-96 overflow-auto whitespace-pre-wrap rounded-lg border border-border bg-muted p-3 font-mono text-xs">
        {lines.length > 0
          ? lines.map((l) => l.message).join("\n")
          : intl.formatMessage(m("web.deploys.logEmpty"))}
      </pre>
    </Section>
  );
}

/** Uploading a zip of the site's files and deploying it. */
function Upload({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const flow = useChangeFlow();
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const pick = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = "";
    if (!file) {
      return;
    }
    setBusy(true);
    try {
      const up = await unwrap(
        api.POST("/api/v1/web/sites/{id}/uploads", {
          params: { path: { id: site.id } },
          body: file as unknown as string,
          bodySerializer: (body: unknown) => body as BodyInit,
          headers: { "Content-Type": "application/zip" },
        }),
      );
      void flow.preview((dryRun) =>
        runAction(
          api,
          kind,
          site.id,
          "deploy",
          { upload: up.upload, message: file.name },
          { dryRun },
        ),
      );
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Section
      title={intl.formatMessage(m("web.deploys.upload"))}
      description={intl.formatMessage(m("web.deploys.uploadHelp"))}
    >
      <div>
        <input
          ref={input}
          type="file"
          accept=".zip,application/zip"
          className="sr-only"
          onChange={(e) => void pick(e)}
          tabIndex={-1}
        />
        <Button variant="outline" busy={busy} onClick={() => input.current?.click()}>
          <FileArchive aria-hidden="true" />
          {intl.formatMessage(m("web.deploys.uploadButton"))}
        </Button>
      </div>
      <ChangeDialog flow={flow} />
    </Section>
  );
}

type WebhookInfo = Schemas["WebhookInfo"];

/** How the server reads the repository and hears of pushes. */
function GitSetup({ site }: { site: Site }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const [asking, setAsking] = useState(false);
  const [made, setMade] = useState<WebhookInfo | null>(null);
  const [busy, setBusy] = useState(false);
  const git = site.spec.source?.git;
  const mayUpdate = allowed("web.site.update");
  const makeSecret = async () => {
    setBusy(true);
    try {
      const info = await unwrap(
        api.POST("/api/v1/web/sites/{id}/webhook-secret", { params: { path: { id: site.id } } }),
      );
      setMade(info as WebhookInfo);
      setAsking(false);
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Section title={intl.formatMessage(m("web.deploys.repository"))} description={git?.url ?? ""}>
      <div className="grid gap-4 sm:grid-cols-2">
        <div className="flex flex-col gap-2 rounded-lg border border-border p-4">
          <span className="flex items-center gap-2 font-medium text-sm">
            <KeyRound className="size-4" aria-hidden="true" />
            {intl.formatMessage(m("web.deploys.key"))}
          </span>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.deploys.keyHelp"))}
          </p>
          {git?.publicKey ? (
            <Input
              readOnly
              value={git.publicKey}
              className="font-mono text-xs"
              onFocus={(e) => e.target.select()}
              aria-label={intl.formatMessage(m("web.deploys.key"))}
            />
          ) : null}
          {mayUpdate ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              size="sm"
              className="w-fit"
              busy={flow.busy}
              onClick={() =>
                void flow.preview(
                  (dryRun) =>
                    unwrap(
                      api.POST("/api/v1/web/sites/{id}/deploy-key", {
                        params: { path: { id: site.id }, query: { dryRun } },
                      }),
                    ),
                  { resend: true },
                )
              }
            >
              {intl.formatMessage(
                git?.publicKey ? m("web.deploys.keyRenew") : m("web.deploys.keyMake"),
              )}
            </Button>
          ) : null}
        </div>
        <div className="flex flex-col gap-2 rounded-lg border border-border p-4">
          <span className="flex items-center gap-2 font-medium text-sm">
            <Webhook className="size-4" aria-hidden="true" />
            {intl.formatMessage(m("web.deploys.webhook"))}
          </span>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(
              git?.autoDeploy ? m("web.deploys.webhookOn") : m("web.deploys.webhookOff"),
            )}
          </p>
          {mayUpdate ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              size="sm"
              className="w-fit"
              onClick={() => setAsking(true)}
            >
              {intl.formatMessage(
                git?.webhookSecret ? m("web.deploys.secretRenew") : m("web.deploys.secretMake"),
              )}
            </Button>
          ) : null}
        </div>
      </div>
      <Dialog
        open={asking || made !== null}
        onOpenChange={(open) => {
          if (!open) {
            setAsking(false);
            setMade(null);
          }
        }}
      >
        <DialogContent>
          <DialogTitle>{intl.formatMessage(m("web.deploys.webhook"))}</DialogTitle>
          {made ? (
            <>
              <DialogDescription>
                {intl.formatMessage(m("web.deploys.secretShown"))}
              </DialogDescription>
              <div className="flex flex-col gap-2">
                <Input
                  readOnly
                  value={made.url}
                  className="font-mono text-xs"
                  onFocus={(e) => e.target.select()}
                  aria-label={intl.formatMessage(m("web.deploys.webhookURL"))}
                />
                <Input
                  readOnly
                  value={made.secret ?? ""}
                  className="font-mono text-xs"
                  onFocus={(e) => e.target.select()}
                  aria-label={intl.formatMessage(m("web.deploys.secret"))}
                />
              </div>
              <DialogFooter>
                <Button onClick={() => setMade(null)}>
                  {intl.formatMessage(m("web.deploys.done"))}
                </Button>
              </DialogFooter>
            </>
          ) : (
            <>
              <DialogDescription>
                {intl.formatMessage(
                  git?.webhookSecret
                    ? m("web.deploys.secretRenewHelp")
                    : m("web.deploys.secretMakeHelp"),
                )}
              </DialogDescription>
              <DialogFooter>
                <Button variant="ghost" onClick={() => setAsking(false)}>
                  {intl.formatMessage(m("web.deploys.cancel"))}
                </Button>
                <Button busy={busy} onClick={() => void makeSecret()}>
                  {intl.formatMessage(m("web.deploys.secretConfirm"))}
                </Button>
              </DialogFooter>
            </>
          )}
        </DialogContent>
      </Dialog>
      <ChangeDialog flow={flow} />
    </Section>
  );
}

/** The previews of the site's branches: where each is, how it is doing, and redeploying or removing it. */
function Previews({ site }: { site: Site }) {
  const intl = useIntl();
  const format = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const { kind, previews, isPending } = usePreviews(site.id);
  const enabled = Boolean(site.spec.previews?.enabled);
  if (!enabled && previews.length === 0) {
    return (
      <Section
        title={intl.formatMessage(m("web.previews.title"))}
        description={intl.formatMessage(m("web.previews.off"))}
      >
        {null}
      </Section>
    );
  }
  const sorted = [...previews].sort((a, b) => a.spec.branch.localeCompare(b.spec.branch));
  return (
    <Section
      title={intl.formatMessage(m("web.previews.title"))}
      description={intl.formatMessage(m("web.previews.help"), {
        days: site.spec.previews?.expireDays || 14,
      })}
    >
      {isPending || !kind ? (
        <Skeleton className="h-16 w-full" />
      ) : sorted.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("web.previews.none"))}
        </p>
      ) : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {sorted.map((p) => (
            <PreviewRow
              key={p.id}
              preview={p}
              format={format}
              mayDeploy={allowed(`${kind.name}.deploy`)}
              mayDelete={allowed(`${kind.name}.delete`)}
              onRedeploy={() =>
                void flow.preview((dryRun) =>
                  runAction(api, kind, p.id, "deploy", undefined, { dryRun }),
                )
              }
              onRemove={() =>
                void flow.preview((dryRun) =>
                  deleteResource(api, kind, p.id, p.revision, { dryRun }),
                )
              }
            />
          ))}
        </ul>
      )}
      <ChangeDialog flow={flow} />
    </Section>
  );
}

function PreviewRow({
  preview,
  format,
  mayDeploy,
  mayDelete,
  onRedeploy,
  onRemove,
}: {
  preview: Preview;
  format: ReturnType<typeof useFormat>;
  mayDeploy: boolean;
  mayDelete: boolean;
  onRedeploy: () => void;
  onRemove: () => void;
}) {
  const intl = useIntl();
  const st = preview.status;
  const phase = phaseOf(preview as unknown as Resource);
  return (
    <li className="flex flex-wrap items-center gap-3 p-3">
      <GitBranch className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="truncate font-medium font-mono text-sm">{preview.spec.branch}</span>
        <span className="text-muted-foreground text-xs">
          {joinDetails(intl, [
            st?.commit?.slice(0, 7),
            st?.deployed
              ? intl.formatMessage(m("web.previews.deployed"), {
                  when: format.relative(new Date(st.deployed)),
                })
              : undefined,
          ])}
        </span>
      </span>
      <StatusDot
        status={phaseStatus[phase] ?? "unknown"}
        label={intl.formatMessage(m("web.state.phase"), { phase })}
      />
      {st?.url ? (
        <Button variant="ghost" size="sm" asChild>
          <a href={st.url} target="_blank" rel="noreferrer">
            <ExternalLink aria-hidden="true" />
            {intl.formatMessage(m("web.previews.open"))}
            <span className="sr-only">{intl.formatMessage(m("web.site.opensNewTab"))}</span>
          </a>
        </Button>
      ) : null}
      {mayDeploy ? (
        <Button variant="outline" size="sm" onClick={onRedeploy}>
          <RefreshCw aria-hidden="true" />
          {intl.formatMessage(m("web.previews.redeploy"))}
        </Button>
      ) : null}
      {mayDelete ? (
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={intl.formatMessage(m("web.previews.remove"), { branch: preview.spec.branch })}
          onClick={onRemove}
        >
          <Trash2 aria-hidden="true" />
        </Button>
      ) : null}
    </li>
  );
}

/** The release of its app a site deploys, as its settings name it. */
function AppRelease({ site }: { site: Site }) {
  const intl = useIntl();
  const format = useFormat();
  const a = site.spec.source?.archive;
  if (!a) {
    return null;
  }
  return (
    <Section
      title={intl.formatMessage(m("web.deploys.app"))}
      description={intl.formatMessage(m("web.deploys.appHelp"))}
    >
      <dl className="grid gap-4 sm:grid-cols-3">
        <Fact label={intl.formatMessage(m("web.deploys.appFile"))}>
          <span className="break-all">{a.url.split("/").pop() || a.url}</span>
        </Fact>
        <Fact label={intl.formatMessage(m("web.deploys.appSize"))}>{format.bytes(a.size)}</Fact>
        <Fact label={intl.formatMessage(m("web.deploys.appChecksum"))}>
          <span className="break-all font-mono text-xs">{a.sha256}</span>
        </Fact>
      </dl>
      {site.spec.release ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("web.deploys.held"), { release: site.spec.release })}
        </p>
      ) : null}
    </Section>
  );
}
