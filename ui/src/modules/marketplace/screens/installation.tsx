import { Link, useParams } from "@tanstack/react-router";
import { ArrowLeft, ArrowUpCircle, HeartPulse, PackageX, Trash2 } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { type Kind, resourcePath, useKinds } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { isMissing } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import { type ApiClient, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import {
  type Installation,
  type Made,
  paths,
  uninstallItem,
  upgradeAddon,
  upgradeItem,
  useInstallation,
  useItem,
} from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import {
  FlagBadges,
  InstallationState,
  ItemIcon,
  KindBadge,
  LicenseLabel,
  PermissionsList,
  placeName,
  selector,
  useChange,
} from "../parts";
import { useAccountNames } from "./installed";

/** Runs an installation's health checks now, as the panel does every five minutes. */
function checkHealth(api: ApiClient, inst: Installation, dryRun: boolean): Promise<ChangeSet> {
  const options = { params: { path: { id: inst.id }, query: { dryRun } }, body: { wait: false } };
  return (
    inst.kind === "core.server_installation"
      ? unwrap(api.POST("/api/v1/core/server-installations/{id}/actions/check", options))
      : unwrap(api.POST("/api/v1/core/installations/{id}/actions/check", options))
  ) as Promise<ChangeSet>;
}

/** The add-on an add-on's installation installed. */
function addonOf(inst: Installation): Made | undefined {
  return (inst.resources ?? []).find(
    (r) => r.kind === "core.addon" || r.kind === "core.account_addon",
  );
}

/**
 * Whether a version is a new major one, as 3.0 is after 2.9. One that starts
 * with the year isn't, as 2027.1 after 2026.12.
 */
function newMajor(from: string, to: string): boolean {
  const [old = NaN, next = NaN] = [from, to].map((v) => Number.parseInt(v, 10));
  return next > old && next < 1000;
}

/**
 * Moving an installation to the version its catalog offers, or to a newer
 * revision of its recipe that keeps the version: what the new version asks
 * for, the license of one that isn't open source, and an add-on's new
 * permissions, to approve before the preview.
 */
function Upgrade({ inst }: { inst: Installation }) {
  const intl = useIntl();
  const revision = inst.upgrade === inst.version;
  const api = useApi();
  const latest = useItem(inst.catalog ?? "", inst.item, undefined, Boolean(inst.catalog));
  const change = useChange();
  const [approved, setApproved] = useState(false);
  const [accepted, setAccepted] = useState(false);
  const [tried, setTried] = useState(false);
  const approveId = useId();
  const acceptId = useId();
  const next = latest.data;
  const addon = addonOf(inst);
  const asksApproval = inst.itemKind === "addon" && next?.addon !== undefined;
  const asksLicense = Boolean(next?.notice) && next?.licenseClass !== inst.licenseClass;
  const manual = inst.strategy === "manual";
  const review = () => {
    setTried(true);
    if ((asksApproval && !approved) || (asksLicense && !accepted)) {
      return;
    }
    const license = asksLicense ? { acceptLicense: true } : {};
    change.start(
      intl.formatMessage(
        m(
          revision
            ? "marketplace.installation.revisionTitle"
            : "marketplace.installation.upgradeTitle",
        ),
        { name: inst.name, version: inst.upgrade },
      ),
      undefined,
      {
        send: (options) =>
          inst.itemKind === "addon" && addon
            ? upgradeAddon(
                api,
                addon.id,
                { ...(next?.addon ? { approved: next.addon.permissions } : {}), ...license },
                options,
              )
            : upgradeItem(api, inst.id, license, options),
      },
    );
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>
          {intl.formatMessage(
            m(
              revision
                ? "marketplace.installation.revisionHeading"
                : "marketplace.installation.upgradeHeading",
            ),
            { version: inst.upgrade },
          )}
        </CardTitle>
        <CardDescription>
          {intl.formatMessage(
            m(
              revision
                ? "marketplace.installation.revisionStrategy"
                : "marketplace.installation.upgradeStrategy",
            ),
            { strategy: selector(inst.strategy || "in-place"), version: inst.version },
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {inst.notes ? <p className="text-sm">{inst.notes}</p> : null}
        {latest.isPending && inst.catalog ? <Skeleton className="h-16 w-full" /> : null}
        {asksApproval && next?.addon ? (
          <PermissionsList addon={next.addon}>
            <div className="flex items-start gap-2">
              <Checkbox
                id={approveId}
                checked={approved}
                onCheckedChange={(v) => setApproved(v === true)}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={approveId}>
                  {intl.formatMessage(m("marketplace.install.approve"), { name: next.addon.name })}
                </Label>
                {tried && !approved ? (
                  <p className="text-critical-danger text-xs" role="alert">
                    {intl.formatMessage(m("marketplace.install.approveMissing"))}
                  </p>
                ) : null}
              </div>
            </div>
          </PermissionsList>
        ) : null}
        {asksLicense && next ? (
          <section
            data-critical=""
            className="critical-area flex flex-col gap-3 rounded-lg border-2 border-critical-warning p-4 text-sm"
          >
            <p>{next.notice}</p>
            <div className="flex items-start gap-2">
              <Checkbox
                id={acceptId}
                checked={accepted}
                onCheckedChange={(v) => setAccepted(v === true)}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={acceptId}>
                  {intl.formatMessage(m("marketplace.install.accept"), {
                    name: next.name,
                    license: next.license,
                  })}
                </Label>
                {tried && !accepted ? (
                  <p className="text-critical-danger text-xs" role="alert">
                    {intl.formatMessage(m("marketplace.install.acceptMissing"))}
                  </p>
                ) : null}
              </div>
            </div>
          </section>
        ) : null}
        {!manual && newMajor(inst.version, inst.upgrade ?? "") ? (
          <Alert tone="info">
            {intl.formatMessage(m("marketplace.installation.major"), { name: inst.name })}
          </Alert>
        ) : null}
        {manual ? (
          <Alert tone="info">{intl.formatMessage(m("marketplace.installation.manual"))}</Alert>
        ) : (
          <Button
            className="w-fit"
            onClick={review}
            busy={latest.isPending && Boolean(inst.catalog)}
          >
            <ArrowUpCircle aria-hidden="true" />
            {intl.formatMessage(
              m(
                revision
                  ? "marketplace.installation.revisionUpgrade"
                  : "marketplace.installation.upgrade",
              ),
              { version: inst.upgrade },
            )}
          </Button>
        )}
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/** Removing what an installation made, keeping what holds data unless asked not to. */
function Uninstall({ inst }: { inst: Installation }) {
  const intl = useIntl();
  const api = useApi();
  const [keep, setKeep] = useState(inst.keepData);
  const change = useChange();
  const keepId = useId();
  const holdsData = (inst.resources ?? []).some((r) => r.data && !r.gone);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("marketplace.installation.uninstallTitle"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m("marketplace.installation.uninstallHelp"), { kind: inst.itemKind })}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {inst.uninstallNotes ? <p className="text-sm">{inst.uninstallNotes}</p> : null}
        {holdsData ? (
          <div className="flex items-start gap-3">
            <Switch id={keepId} checked={keep} onCheckedChange={setKeep} />
            <div className="flex flex-col gap-0.5">
              <Label htmlFor={keepId}>
                {intl.formatMessage(m("marketplace.installation.keep"))}
              </Label>
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(
                  m(keep ? "marketplace.installation.keepOn" : "marketplace.installation.keepOff"),
                )}
              </p>
            </div>
          </div>
        ) : null}
        <Button
          aria-haspopup="dialog"
          variant="outline"
          className="w-fit"
          onClick={() =>
            change.start(
              intl.formatMessage(m("marketplace.installation.uninstallChange"), {
                name: inst.name,
              }),
              undefined,
              { send: (options) => uninstallItem(api, inst.id, keep, options) },
            )
          }
        >
          <Trash2 aria-hidden="true" />
          {intl.formatMessage(m("marketplace.installation.uninstall"))}
        </Button>
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/**
 * What an installation made, each leading to its own screen when its kind
 * has screens. A hidden kind has none, as the DNS records a DNS template
 * adds don't: their zone's screen shows them.
 */
function MadeList({ inst, kinds }: { inst: Installation; kinds: readonly Kind[] }) {
  const intl = useIntl();
  const labels = useKindLabels();
  const made = inst.resources ?? [];
  if (made.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("marketplace.installation.madeNone"))}
      </p>
    );
  }
  return (
    <ul className="flex flex-col gap-2">
      {made.map((r) => {
        const kind = kinds.find((k) => k.name === r.kind);
        return (
          <li key={r.id} className="flex flex-wrap items-center justify-between gap-2 text-sm">
            <span className="flex min-w-0 flex-col gap-0.5">
              {kind && !kind.ui.hidden && !r.gone ? (
                <Link to={resourcePath(kind, r.id)} className="text-primary hover:underline">
                  {labels.kind(r.kind)}
                </Link>
              ) : (
                <span>{labels.kind(r.kind)}</span>
              )}
              <span className="font-mono text-muted-foreground text-xs" translate="no">
                {r.name}
              </span>
            </span>
            <span className="flex flex-wrap items-center gap-2">
              {r.data ? (
                <Badge variant="neutral">
                  {intl.formatMessage(m("marketplace.installation.data"))}
                </Badge>
              ) : null}
              {r.gone ? (
                <StatusDot
                  status="off"
                  label={intl.formatMessage(m("marketplace.installation.gone"))}
                />
              ) : (
                <InstallationState phase={r.phase ?? "pending"} />
              )}
            </span>
          </li>
        );
      })}
    </ul>
  );
}

/**
 * Something installed: how it is, its health checks, a newer version its
 * catalog offers, what its catalog says of it now, what it made and where
 * it came from; upgrading and uninstalling, each previewed first.
 */
function InstallationScreen() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const { installationId } = useParams({ strict: false }) as { installationId: string };
  const query = useInstallation(installationId);
  const accounts = useAccountNames();
  const kinds = useKinds();
  const check = useChange();
  const inst = query.data;
  const back = (
    <Button asChild variant="ghost" className="w-fit">
      <Link activeOptions={{ exact: true }} to={paths.installed}>
        <ArrowLeft className="rtl:rotate-180" aria-hidden="true" />
        {intl.formatMessage(m("marketplace.installation.back"))}
      </Link>
    </Button>
  );
  if (query.isPending) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4" aria-busy="true">
        <Skeleton className="h-16 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (query.isError || !inst) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4">
        {back}
        {isMissing(query.error) ? (
          <EmptyState
            headingLevel={1}
            icon={PackageX}
            title={intl.formatMessage(m("marketplace.installation.missing"))}
            description={intl.formatMessage(m("marketplace.installation.missingHelp"))}
          />
        ) : (
          <ErrorState
            headingLevel={1}
            title={intl.formatMessage(m("marketplace.installation.failed"))}
            error={query.error}
            onRetry={() => void query.refetch()}
          />
        )}
      </div>
    );
  }
  const kindName = inst.kind;
  const mayChange = allowed(`${kindName}.update`);
  const mayRemove = allowed(`${kindName}.delete`);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      {back}
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 items-start gap-4">
          <ItemIcon
            catalog={inst.catalog ?? ""}
            item={inst.item}
            hasIcon={Boolean(inst.catalog)}
            size="lg"
          />
          <div className="flex min-w-0 flex-col gap-1">
            <h1 className="font-semibold text-2xl">{inst.name}</h1>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.installed.versionAt"), {
                version: inst.version,
                place: placeName(intl, inst, accounts),
              })}
            </p>
            <div className="mt-1 flex flex-wrap items-center gap-1.5">
              <InstallationState phase={inst.phase} />
              <KindBadge kind={inst.itemKind} />
              <LicenseLabel licenseClass={inst.licenseClass} />
              <FlagBadges broken={inst.broken} unmaintained={inst.unmaintained} />
            </div>
          </div>
        </div>
        {allowed(`${kindName}.check`) ? (
          <Button
            variant="outline"
            onClick={() =>
              check.start(
                intl.formatMessage(m("marketplace.installation.checkTitle"), { name: inst.name }),
                undefined,
                {
                  send: (options) => checkHealth(api, inst, options.dryRun ?? false),
                },
              )
            }
          >
            <HeartPulse aria-hidden="true" />
            {intl.formatMessage(m("marketplace.installation.check"))}
          </Button>
        ) : null}
      </header>

      {inst.message && inst.phase !== "ready" ? (
        <Alert
          tone={inst.phase === "failed" ? "danger" : inst.phase === "applying" ? "info" : "warning"}
        >
          {codedText(intl, inst)}
        </Alert>
      ) : null}
      {inst.broken ? (
        <Alert tone="danger" title={intl.formatMessage(m("marketplace.item.brokenTitle"))}>
          {intl.formatMessage(m("marketplace.installation.broken"))}
        </Alert>
      ) : null}
      {inst.unmaintained ? (
        <Alert tone="warning" title={intl.formatMessage(m("marketplace.item.unmaintainedTitle"))}>
          {intl.formatMessage(m("marketplace.installation.unmaintained"))}
        </Alert>
      ) : null}
      {!inst.listed ? (
        <Alert tone="info">{intl.formatMessage(m("marketplace.installation.unlisted"))}</Alert>
      ) : null}

      {inst.upgrade && mayChange ? <Upgrade inst={inst} /> : null}

      <div className="grid gap-6 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.installation.health"))}</CardTitle>
            {inst.checkedAt ? (
              <CardDescription>
                {intl.formatMessage(m("marketplace.installation.checkedAt"), {
                  when: f.relative(new Date(inst.checkedAt)),
                })}
              </CardDescription>
            ) : null}
          </CardHeader>
          <CardContent>
            {(inst.health ?? []).length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("marketplace.installation.healthNone"))}
              </p>
            ) : (
              <ul className="flex flex-col gap-2 text-sm">
                {(inst.health ?? []).map((h) => (
                  <li key={`${h.type}:${h.target}`} className="flex flex-col gap-0.5">
                    <StatusDot
                      status={h.ok ? "ok" : h.pending ? "pending" : "error"}
                      label={intl.formatMessage(m("marketplace.item.check"), {
                        type: h.type,
                        target: (
                          <code key="target" className="break-all font-mono text-xs" translate="no">
                            {h.target}
                          </code>
                        ),
                      })}
                    />
                    {!h.ok && h.message ? (
                      <span className="ps-4 text-muted-foreground text-xs">{h.message}</span>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.installation.made"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <MadeList inst={inst} kinds={kinds.data ?? []} />
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("marketplace.installation.source"))}</CardTitle>
        </CardHeader>
        <CardContent>
          <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.installation.from"))}
            </dt>
            <dd>
              {inst.module
                ? intl.formatMessage(m("marketplace.installation.fromModule"), {
                    module: inst.module,
                  })
                : intl.formatMessage(m("marketplace.installation.fromCatalog"), {
                    catalog: inst.catalogName ?? "",
                    official: inst.official ? "yes" : "no",
                  })}
            </dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.item.license"))}
            </dt>
            <dd>
              {intl.formatMessage(m("marketplace.item.licenseValue"), {
                license: inst.license,
                class: selector(inst.licenseClass),
              })}
            </dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.installation.recipe"))}
            </dt>
            <dd className="break-all font-mono text-xs" translate="no">
              {inst.recipeSha256}
            </dd>
            {inst.indexSha256 ? (
              <>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("marketplace.installation.index"))}
                </dt>
                <dd className="break-all font-mono text-xs" translate="no">
                  {inst.indexSha256}
                </dd>
              </>
            ) : null}
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.installation.since"))}
            </dt>
            <dd>
              <time dateTime={inst.createdAt}>{f.dateTime(new Date(inst.createdAt))}</time>
            </dd>
          </dl>
          {Object.keys(inst.inputs ?? {}).length > 0 ? (
            <div className="mt-4 flex flex-col gap-2">
              <h3 className="font-medium text-sm">
                {intl.formatMessage(m("marketplace.installation.inputs"))}
              </h3>
              <dl className="grid gap-x-6 gap-y-1 text-sm sm:grid-cols-[max-content_1fr]">
                {Object.entries(inst.inputs ?? {}).map(([name, value]) => (
                  <div key={name} className="contents">
                    <dt className="font-mono text-muted-foreground text-xs" translate="no">
                      {name}
                    </dt>
                    <dd className="break-all">{String(value)}</dd>
                  </div>
                ))}
              </dl>
            </div>
          ) : null}
        </CardContent>
      </Card>

      {mayRemove ? <Uninstall inst={inst} /> : null}
      {check.dialog}
    </div>
  );
}

export default withMarketplaceMessages(InstallationScreen);
