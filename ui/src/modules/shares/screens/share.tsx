import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowLeft, Camera, MoreHorizontal, Trash2 } from "lucide-react";
import { useIntl } from "react-intl";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import { servedAt } from "@/lib/served";
import {
  asResource,
  macAddress,
  paths,
  quotaShare,
  type Share,
  useShare,
  useShareGroups,
  useShareUsers,
} from "../api";
import {
  CopyButton,
  Fact,
  m,
  ProtocolBadges,
  Section,
  ShareState,
  useChange,
  withScreenMessages,
} from "../parts";

/** A share's own screen: how clients reach it, its space, who may use it, its snapshots and recycle bin. */
function ShareScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { shareId } = useParams({ strict: false }) as { shareId: string };
  const { kind, share, isPending, isError, error, refetch } = useShare(shareId);
  const changes = useResourceChanges();
  const change = useChange();
  const moduleTabs = useDetailTabs(kind?.name);
  useShowOnScreen(kind && share ? { kind: kind.name, resource: asResource(share) } : null);

  if (isPending || !kind) {
    return (
      <div className="mx-auto flex max-w-4xl flex-col gap-4">
        <Skeleton className="h-10 w-64" />
        <Skeleton className="h-48 w-full" />
      </div>
    );
  }
  if (isError || !share) {
    return (
      <ErrorState
        className="mx-auto max-w-4xl"
        title={intl.formatMessage(m("shares.share.failed"))}
        error={error}
        headingLevel={1}
        onRetry={() => void refetch()}
      />
    );
  }
  const action = (name: string) => kind.actions?.find((a) => a.name === name);
  const launch = (name: string) => {
    const a = action(name);
    if (a) {
      changes.launch({ kind, resources: [asResource(share)], action: a });
    }
  };
  const may = (name: string) => allowed(`${kind.name}.${name}`);
  const deleting = Boolean(share.deletedAt);
  const status = share.status;
  const canSnapshot = Boolean(share.spec.snapshots?.enabled) && may("snapshot") && !deleting;
  // Snapshots stay when their schedule is turned off, until removed here,
  // one by one or all at once; what is removed has its name typed first.
  const removeSnapshots =
    may("delete_snapshots") && !deleting
      ? (names?: string[]) => {
          const [one] = names ?? [];
          change.start(
            one
              ? intl.formatMessage(m("shares.snapshots.removeOneTitle"), { snapshot: one })
              : intl.formatMessage(m("shares.snapshots.removeAllTitle"), {
                  share: share.spec.name,
                }),
            intl.formatMessage(m("shares.snapshots.removeHelp")),
            {
              send: (options) =>
                runAction(api, kind, share.id, "delete_snapshots", names ? { names } : {}, options),
            },
            { confirmText: one ?? share.spec.name },
          );
        }
      : undefined;

  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-col gap-3">
        <Link
          activeOptions={{ exact: true }}
          to={paths.shares}
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m("shares.share.back"))}
        </Link>
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex min-w-0 flex-col gap-1">
            <div className="flex flex-wrap items-center gap-3">
              <h1 className="truncate font-semibold text-2xl">{share.spec.name}</h1>
              <ShareState share={share} />
            </div>
            <div className="flex flex-wrap items-center gap-2 text-muted-foreground text-sm">
              {share.spec.description ? <span>{share.spec.description}</span> : null}
              <ProtocolBadges spec={share.spec} />
            </div>
          </div>
          {deleting ? null : (
            <div className="flex items-center gap-2">
              {canSnapshot ? (
                <Button aria-haspopup="dialog" onClick={() => launch("snapshot")}>
                  <Camera aria-hidden="true" />
                  {intl.formatMessage(m("shares.share.snapshot"))}
                </Button>
              ) : may("update") ? (
                <Button asChild>
                  <Link to={paths.editShare(share.id)}>
                    {intl.formatMessage(m("shares.share.edit"))}
                  </Link>
                </Button>
              ) : null}
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    variant="outline"
                    size="icon"
                    aria-label={intl.formatMessage(m("shares.share.more"))}
                  >
                    <MoreHorizontal aria-hidden="true" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  {canSnapshot && may("update") ? (
                    <DropdownMenuItem
                      onSelect={() => void navigate({ to: paths.editShare(share.id) })}
                    >
                      {intl.formatMessage(m("shares.share.edit"))}
                    </DropdownMenuItem>
                  ) : null}
                  {share.spec.recycleBin?.enabled && may("empty_recycle_bin") ? (
                    <DropdownMenuItem onSelect={() => launch("empty_recycle_bin")}>
                      {intl.formatMessage(m("shares.share.emptyRecycle"))}
                    </DropdownMenuItem>
                  ) : null}
                  {may("delete") ? (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        className="text-danger"
                        onSelect={() =>
                          changes.launch({
                            kind,
                            resources: [asResource(share)],
                            onApplied: () => void navigate({ to: paths.shares }),
                          })
                        }
                      >
                        <Trash2 aria-hidden="true" />
                        {intl.formatMessage(m("shares.share.delete"))}
                      </DropdownMenuItem>
                    </>
                  ) : null}
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          )}
        </div>
        {status?.phase === "failed" || status?.phase === "degraded" ? (
          status.message ? (
            <Alert
              tone={status.phase === "failed" ? "danger" : "warning"}
              title={intl.formatMessage(m("shares.share.trouble"))}
            >
              {codedText(intl, status)}
            </Alert>
          ) : null
        ) : status?.phase === "pending" && status.message ? (
          <Alert tone="info" title={intl.formatMessage(m("shares.share.waiting"))}>
            {codedText(intl, status)}
          </Alert>
        ) : null}
        {status?.suspended ? (
          <Alert tone="warning" title={intl.formatMessage(m("shares.share.suspended"))}>
            {intl.formatMessage(m("shares.share.suspendedHelp"))}
          </Alert>
        ) : null}
        {status?.snapshotError ? (
          <Alert tone="warning" title={intl.formatMessage(m("shares.share.snapshotFailed"))}>
            {status.snapshotError}
          </Alert>
        ) : null}
      </header>

      <Tabs defaultValue="overview">
        <TabsList className="flex-wrap">
          <TabsTrigger value="overview">
            {intl.formatMessage(m("shares.share.overview"))}
          </TabsTrigger>
          {moduleTabs.map((t) => (
            <TabsTrigger key={`${t.module}:${t.id}`} value={`${t.module}:${t.id}`}>
              {intl.formatMessage(t.title)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="overview" className="flex flex-col gap-8 pt-4">
          <Connect share={share} />
          <Space share={share} />
          <Access share={share} />
          <Snapshots share={share} {...(removeSnapshots ? { onRemove: removeSnapshots } : {})} />
          <RecycleBin share={share} />
        </TabsContent>
        {moduleTabs.map((t) => (
          <TabsContent key={`${t.module}:${t.id}`} value={`${t.module}:${t.id}`} className="pt-4">
            <DetailTabContent tab={t} context={{ kind: kind.name, resource: asResource(share) }} />
          </TabsContent>
        ))}
      </Tabs>
      {changes.dialog}
      {change.dialog}
    </div>
  );
}

/** Where clients reach the share, ready to copy. */
function Connect({ share }: { share: Share }) {
  const intl = useIntl();
  const s = share.status;
  const rows: { label: string; value: string }[] = [];
  if (s?.smb) {
    rows.push({ label: intl.formatMessage(m("shares.connect.windows")), value: s.smb });
    rows.push({ label: intl.formatMessage(m("shares.connect.mac")), value: macAddress(s.smb) });
  }
  if (s?.nfs) {
    rows.push({
      label: intl.formatMessage(m("shares.connect.nfs")),
      value: `mount -t nfs4 ${s.nfs} /mnt/${share.spec.name}`,
    });
  }
  const webdav = servedAt({
    url: s?.webdav,
    port: s?.webdavPort,
    path: `/${encodeURIComponent(share.spec.name)}/`,
  });
  if (webdav) {
    rows.push({ label: intl.formatMessage(m("shares.connect.webdav")), value: webdav });
  }
  return (
    <Section
      title={intl.formatMessage(m("shares.connect.title"))}
      description={intl.formatMessage(m("shares.connect.description"))}
    >
      {rows.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("shares.connect.none"))}
        </p>
      ) : (
        <Card>
          <CardContent className="flex flex-col divide-y divide-border">
            {rows.map((r) => (
              <div key={r.label} className="flex flex-wrap items-center justify-between gap-2 py-2">
                <span className="text-muted-foreground text-sm">{r.label}</span>
                <span className="flex min-w-0 items-center gap-1">
                  <code className="truncate font-mono text-sm" translate="no">
                    {r.value}
                  </code>
                  <CopyButton
                    text={r.value}
                    label={intl.formatMessage(m("shares.connect.copy"), { what: r.label })}
                  />
                </span>
              </div>
            ))}
          </CardContent>
        </Card>
      )}
      {share.spec.timeMachine?.enabled ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("shares.connect.timeMachine"))}
        </p>
      ) : null}
      {s?.nfs ? <KeptIDs share={share} /> : null}
    </Section>
  );
}

/**
 * Which group the users of NFS clients who keep their own IDs need: the
 * share's files are the shares' group's alone, so without a group of the
 * same ID on their machine the share looks broken to them.
 */
function KeptIDs({ share }: { share: Share }) {
  const intl = useIntl();
  const clients = (share.spec.nfs?.clients ?? [])
    .filter((c) => c.squash === "root" || c.squash === "none")
    .map((c) => c.network);
  if (clients.length === 0) {
    return null;
  }
  const values = { clients: intl.formatList(clients) };
  const gid = share.status?.nfsGroupId;
  return (
    <p className="text-muted-foreground text-sm">
      {gid
        ? intl.formatMessage(m("shares.connect.nfsGroup"), { ...values, gid: String(gid) })
        : intl.formatMessage(m("shares.connect.nfsGroupUnknown"), values)}
    </p>
  );
}

/** What the share takes, against its quota. */
function Space({ share }: { share: Share }) {
  const intl = useIntl();
  const format = useFormat();
  const used = share.status?.usedBytes ?? 0;
  const quota = share.spec.quotaBytes ?? 0;
  const full = quotaShare(share);
  return (
    <Section title={intl.formatMessage(m("shares.space.title"))}>
      <dl className="grid gap-4 sm:grid-cols-3">
        <Fact label={intl.formatMessage(m("shares.space.used"))}>
          {used > 0
            ? format.bytes(used, { binary: true })
            : intl.formatMessage(m("shares.space.unmeasured"))}
        </Fact>
        <Fact label={intl.formatMessage(m("shares.space.quota"))}>
          {quota > 0
            ? format.bytes(quota, { binary: true })
            : intl.formatMessage(m("shares.space.noQuota"))}
        </Fact>
        <Fact label={intl.formatMessage(m("shares.space.where"))}>
          <code className="break-all font-mono text-xs" translate="no">
            {share.status?.path || intl.formatMessage(m("shares.space.noVolume"))}
          </code>
        </Fact>
      </dl>
      {full !== undefined ? (
        <Progress
          value={full * 100}
          tone={full >= 0.9 ? "danger" : full >= 0.75 ? "warning" : "accent"}
          aria-label={intl.formatMessage(m("shares.list.fullness"), { share: full })}
        />
      ) : null}
    </Section>
  );
}

/** Who may use the share, and how. */
function Access({ share }: { share: Share }) {
  const intl = useIntl();
  const { users } = useShareUsers();
  const { groups } = useShareGroups();
  const name = (id: string | undefined) =>
    users.find((u) => u.id === id)?.spec.name ??
    groups.find((g) => g.id === id)?.spec.name ??
    id ??
    "";
  const grants = share.spec.access ?? [];
  return (
    <Section
      title={intl.formatMessage(m("shares.access.title"))}
      actions={
        <Button asChild variant="outline" size="sm">
          <Link to={paths.users}>{intl.formatMessage(m("shares.access.manage"))}</Link>
        </Button>
      }
    >
      {grants.length === 0 && (share.spec.guest ?? "off") === "off" ? (
        <Alert tone="warning">{intl.formatMessage(m("shares.access.nobody"))}</Alert>
      ) : (
        <ul className="flex flex-col gap-1">
          {grants.map((g) => (
            <li key={g.user || g.group} className="flex items-center justify-between gap-2 text-sm">
              <span>
                {intl.formatMessage(m(g.group ? "shares.access.group" : "shares.access.user"), {
                  name: name(g.user || g.group),
                })}
              </span>
              <Badge variant="outline">
                {intl.formatMessage(
                  m(g.access === "write" ? "shares.access.write" : "shares.access.read"),
                )}
              </Badge>
            </li>
          ))}
        </ul>
      )}
      <dl className="grid gap-4 sm:grid-cols-3">
        <Fact label={intl.formatMessage(m("shares.form.guests"))}>
          {intl.formatMessage(m("shares.form.guest"), { guest: share.spec.guest ?? "off" })}
        </Fact>
        <Fact label={intl.formatMessage(m("shares.form.readOnly"))}>
          {intl.formatMessage(m("shares.yesNo"), { value: String(Boolean(share.spec.readOnly)) })}
        </Fact>
        <Fact label={intl.formatMessage(m("shares.form.hidden"))}>
          {intl.formatMessage(m("shares.yesNo"), { value: String(Boolean(share.spec.hidden)) })}
        </Fact>
      </dl>
      {share.spec.openFiles ? (
        <p className="text-sm text-muted-foreground">
          {intl.formatMessage(m("shares.access.open"))}
        </p>
      ) : null}
    </Section>
  );
}

/**
 * The share's snapshots, which Windows lists as previous versions, with
 * their removal for those who may: one at a time, or all of them, as once
 * the share takes no more.
 */
function Snapshots({ share, onRemove }: { share: Share; onRemove?: (names?: string[]) => void }) {
  const intl = useIntl();
  const snaps = share.status?.snapshots ?? [];
  const sn = share.spec.snapshots;
  return (
    <Section
      title={intl.formatMessage(m("shares.snapshots.title"))}
      description={
        sn?.enabled
          ? intl.formatMessage(m("shares.snapshots.schedule"), {
              schedule: sn.schedule || "daily",
              keep: sn.keep || 14,
            })
          : snaps.length > 0
            ? intl.formatMessage(m("shares.snapshots.offKept"), { count: snaps.length })
            : intl.formatMessage(m("shares.snapshots.off"))
      }
      actions={
        onRemove && snaps.length > 1 ? (
          <Button variant="outline" size="sm" onClick={() => onRemove()}>
            {intl.formatMessage(m("shares.snapshots.removeAll"))}
          </Button>
        ) : null
      }
    >
      {snaps.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("shares.snapshots.none"))}
        </p>
      ) : (
        <ul className="flex flex-col gap-1">
          {snaps.map((s) => {
            const taken = intl.formatDate(s.taken, { dateStyle: "medium", timeStyle: "short" });
            return (
              <li key={s.name} className="flex flex-wrap items-center gap-2 text-sm">
                <span className="flex-1">{taken}</span>
                <code className="font-mono text-muted-foreground text-xs" translate="no">
                  {s.name}
                </code>
                {onRemove ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    aria-label={intl.formatMessage(m("shares.snapshots.removeOne"), { taken })}
                    onClick={() => onRemove([s.name])}
                  >
                    {intl.formatMessage(m("shares.snapshots.remove"))}
                  </Button>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
      {sn?.enabled ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("shares.snapshots.windows"))}
        </p>
      ) : null}
    </Section>
  );
}

/** What the recycle bin holds of what people deleted. */
function RecycleBin({ share }: { share: Share }) {
  const intl = useIntl();
  const format = useFormat();
  const rb = share.spec.recycleBin;
  if (!rb?.enabled) {
    return null;
  }
  return (
    <Section
      title={intl.formatMessage(m("shares.recycle.title"))}
      description={intl.formatMessage(m("shares.recycle.keeps"), { days: rb.keepDays ?? 0 })}
    >
      <p className="text-sm">
        {intl.formatMessage(m("shares.recycle.holds"), {
          files: share.status?.recycleFiles ?? 0,
          size: format.bytes(share.status?.recycleBytes ?? 0, { binary: true }),
        })}
      </p>
    </Section>
  );
}

export default withScreenMessages(ShareScreen);
