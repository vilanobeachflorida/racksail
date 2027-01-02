import { Link, useSearch } from "@tanstack/react-router";
import {
  ArchiveRestore,
  CalendarClock,
  CircleCheck,
  HardDriveUpload,
  History,
  KeyRound,
  Package,
  Play,
} from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { EmptyState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  backUpAccount,
  base,
  type Coverage,
  type Destination,
  list,
  type Owner,
  type Point,
  type Policy,
  useDestinations,
  useHomeOwner,
  useOverview,
  usePolicies,
} from "./api";
import { m } from "./ids";
import {
  BackupsScreen,
  frequencyMessages,
  Gate,
  OutcomeDot,
  retentionText,
  ScreenHeader,
  Section,
  SourceBadge,
  TestDot,
  typeMessages,
} from "./parts";

/** The newest restore points, each opening in the time browser. */
export function PointList({ points, label }: { points: readonly Point[]; label: string }) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <ul
      className="flex flex-col divide-y divide-border rounded-lg border border-border"
      aria-label={label}
    >
      {points.map((p) => (
        <li key={p.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
          <div className="flex min-w-0 flex-col gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{f.dateTime(new Date(p.time))}</span>
              <SourceBadge source={p.source} />
              {p.destinationName ? (
                <span className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("backups.point.at"), { destination: p.destinationName })}
                </span>
              ) : null}
            </div>
            <span className="text-muted-foreground text-sm">
              {joinDetails(intl, [p.reason, p.originName])}
            </span>
          </div>
          <Button asChild size="sm" variant="outline">
            <Link to={`${base}/restore?point=${encodeURIComponent(p.id)}`}>
              {intl.formatMessage(m("backups.point.browse"))}
            </Link>
          </Button>
        </li>
      ))}
    </ul>
  );
}

/** How the policies that take an owner back it up. */
function CoverageTable({ policies, account }: { policies: readonly Coverage[]; account: boolean }) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <Table aria-label={intl.formatMessage(m("backups.overview.policies"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("backups.col.policy"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.often"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.keeps"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.next"))}</TableHead>
          {account ? null : <TableHead>{intl.formatMessage(m("backups.col.last"))}</TableHead>}
        </TableRow>
      </TableHeader>
      <TableBody>
        {policies.map((c) => (
          <TableRow key={c.policy}>
            <TableCell>
              {account ? (
                <span className="font-medium">{c.name}</span>
              ) : (
                <Link
                  to={`${base}/policies/${c.policy}`}
                  className="font-medium hover:underline focus-visible:focus-ring"
                >
                  {c.name}
                </Link>
              )}
              {c.paused ? (
                <Badge variant="outline" className="ms-2">
                  {intl.formatMessage(m("backups.policy.paused"))}
                </Badge>
              ) : null}
            </TableCell>
            <TableCell>{intl.formatMessage(frequencyMessages[c.frequency])}</TableCell>
            <TableCell>{retentionText(intl, c.keep)}</TableCell>
            <TableCell className="tabular-nums">
              {c.next && !c.paused ? f.relative(new Date(c.next)) : f.none}
            </TableCell>
            {account ? null : (
              <TableCell>
                <OutcomeDot outcome={c.last?.outcome} />
              </TableCell>
            )}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** What is left to set up before anything is backed up, in order. */
function SetUp({
  hasKey,
  destinations,
  policies,
}: {
  hasKey: boolean;
  destinations: number;
  policies: number;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const steps = [
    {
      done: hasKey,
      icon: KeyRound,
      title: m("backups.setup.key"),
      help: m("backups.setup.keyHelp"),
      to: `${base}/key`,
      permission: "backups.destination.key",
    },
    {
      done: destinations > 0,
      icon: HardDriveUpload,
      title: m("backups.setup.destination"),
      help: m("backups.setup.destinationHelp"),
      to: `${base}/destinations/new`,
      permission: "backups.destination.create",
    },
    {
      done: policies > 0,
      icon: CalendarClock,
      title: m("backups.setup.policy"),
      help: m("backups.setup.policyHelp"),
      to: `${base}/policies/new`,
      permission: "backups.policy.create",
    },
  ];
  // Each step needs the one before, so only the first left to do is offered.
  const next = steps.findIndex((s) => !s.done);
  return (
    <Section title={intl.formatMessage(m("backups.setup.title"))}>
      <ol className="flex flex-col gap-2">
        {steps.map((s, i) => (
          <li
            key={s.to}
            className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border p-4"
          >
            <div className="flex items-start gap-3">
              {s.done ? (
                <CircleCheck className="mt-0.5 size-5 text-success" aria-hidden="true" />
              ) : (
                <s.icon className="mt-0.5 size-5 text-muted-foreground" aria-hidden="true" />
              )}
              <div className="flex flex-col gap-0.5">
                <span className="font-medium">
                  {intl.formatMessage(m("backups.setup.step"), {
                    n: i + 1,
                    step: intl.formatMessage(s.title),
                  })}
                  {s.done ? (
                    <span className="sr-only">{intl.formatMessage(m("backups.setup.done"))}</span>
                  ) : null}
                </span>
                <span className="text-muted-foreground text-sm">{intl.formatMessage(s.help)}</span>
              </div>
            </div>
            {i === next && allowed(s.permission) ? (
              <Button asChild>
                <Link to={s.to}>{intl.formatMessage(s.title)}</Link>
              </Button>
            ) : null}
          </li>
        ))}
      </ol>
    </Section>
  );
}

/** What needs someone's attention among the server's backups. */
function Attention({
  policies,
  destinations,
}: {
  policies: readonly Policy[];
  destinations: readonly Destination[];
}) {
  const intl = useIntl();
  const items: {
    key: string;
    tone: "danger" | "warning";
    title: string;
    body?: string;
    to: string;
  }[] = [];
  for (const p of policies) {
    const last = p.status?.last;
    if (last && (last.outcome === "failed" || last.outcome === "partial")) {
      items.push({
        key: `policy-${p.id}`,
        tone: last.outcome === "failed" ? "danger" : "warning",
        title: intl.formatMessage(m("backups.attention.run"), {
          policy: p.spec.name,
          outcome: last.outcome,
        }),
        ...(last.message ? { body: last.message } : {}),
        to: `${base}/policies/${p.id}`,
      });
    }
  }
  for (const d of destinations) {
    const s = d.status;
    if (s?.phase === "failed") {
      items.push({
        key: `dest-${d.id}`,
        tone: "danger",
        title: intl.formatMessage(m("backups.attention.destination"), { destination: d.spec.name }),
        ...(s.message ? { body: s.message } : {}),
        to: `${base}/destinations/${d.id}`,
      });
    }
    for (const [what, test] of [
      ["check", s?.check],
      ["test", s?.test],
    ] as const) {
      if (test && !test.passed) {
        items.push({
          key: `${what}-${d.id}`,
          tone: "danger",
          title: intl.formatMessage(m("backups.attention.test"), {
            destination: d.spec.name,
            what,
          }),
          ...(test.message ? { body: test.message } : {}),
          to: `${base}/destinations/${d.id}`,
        });
      }
    }
  }
  if (items.length === 0) {
    const ran = policies.some((p) => p.status?.last);
    return (
      <Alert
        tone={ran ? "success" : "info"}
        title={intl.formatMessage(
          ran ? m("backups.attention.none") : m("backups.attention.notYet"),
        )}
      >
        {intl.formatMessage(
          ran ? m("backups.attention.noneHelp") : m("backups.attention.notYetHelp"),
        )}
      </Alert>
    );
  }
  return (
    <ul className="flex flex-col gap-2">
      {items.map((a) => (
        <li key={a.key}>
          <Alert
            tone={a.tone}
            title={a.title}
            actions={
              <Button asChild size="sm" variant="outline">
                <Link to={a.to}>{intl.formatMessage(m("backups.attention.open"))}</Link>
              </Button>
            }
          >
            {a.body}
          </Alert>
        </li>
      ))}
    </ul>
  );
}

/** The destinations, with how their last checks and restore tests went. */
function DestinationSummary({ destinations }: { destinations: readonly Destination[] }) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <Table aria-label={intl.formatMessage(m("backups.overview.destinations"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("backups.col.destination"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.size"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.lastBackup"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.check"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.test"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {destinations.map((d) => (
          <TableRow key={d.id}>
            <TableCell>
              <span className="flex flex-col">
                <Link
                  to={`${base}/destinations/${d.id}`}
                  className="font-medium hover:underline focus-visible:focus-ring"
                >
                  {d.spec.name}
                </Link>
                <span className="text-muted-foreground text-xs">
                  {intl.formatMessage(typeMessages[d.spec.type])}
                </span>
              </span>
            </TableCell>
            <TableCell className="tabular-nums">
              {d.status?.sizeBytes ? f.bytes(d.status.sizeBytes) : f.none}
            </TableCell>
            <TableCell className="tabular-nums">
              {d.status?.lastBackup ? f.relative(new Date(d.status.lastBackup)) : f.none}
            </TableCell>
            <TableCell>
              <TestDot test={d.status?.check} />
            </TableCell>
            <TableCell>
              <TestDot test={d.status?.test} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** Starts a backup of an account now, after saying what it takes. */
function BackUpNow({ owner, policies }: { owner: Owner; policies: readonly Coverage[] }) {
  const intl = useIntl();
  const api = useApi();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  if (owner.level !== "account" || !owner.id || policies.length === 0) {
    return null;
  }
  const account = owner.id;
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={setOpen}
      destructive={false}
      trigger={
        <Button variant="outline">
          <Play aria-hidden="true" />
          {intl.formatMessage(m("backups.account.backUp"))}
        </Button>
      }
      title={intl.formatMessage(m("backups.account.backUpTitle"))}
      description={intl.formatMessage(m("backups.account.backUpHelp"), {
        policies: intl.formatList(policies.map((p) => p.name)),
      })}
      confirmLabel={intl.formatMessage(m("backups.account.backUp"))}
      busy={busy}
      onConfirm={async () => {
        setBusy(true);
        try {
          const started = await backUpAccount(api, account);
          toast.success(
            intl.formatMessage(m("backups.account.started"), { count: list(started.jobs).length }),
          );
          setOpen(false);
        } catch (error) {
          toast.error(errorMessage(intl, error));
        } finally {
          setBusy(false);
        }
      }}
    />
  );
}

function Overview() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const home = useHomeOwner();
  const search = useSearch({ strict: false }) as { account?: unknown };
  // The server's people can look at one account as its people see it.
  const owner: Owner =
    home.level === "server" && typeof search.account === "string"
      ? { level: "account", id: search.account }
      : home;
  const account = owner.level === "account";
  const overview = useOverview(owner);
  const policies = usePolicies();
  const destinations = useDestinations();
  const ov = overview.data;
  const policyList = list(ov?.policies);
  const latest = list(ov?.latest);
  const key = ov?.key;
  const needsSetup =
    !account &&
    allowed("backups.destination.read") &&
    (!key?.exists || destinations.items.length === 0 || policies.items.length === 0);
  const nextRun = policyList
    .filter((p) => p.next && !p.paused)
    .map((p) => new Date(p.next as string).getTime())
    .sort((a, b) => a - b)[0];
  return (
    <Gate
      pending={overview.isPending}
      error={overview.error}
      failed={intl.formatMessage(m("backups.overview.failed"))}
      onRetry={() => void overview.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.overview.title"))}
          description={intl.formatMessage(
            account ? m("backups.overview.accountDescription") : m("backups.overview.description"),
          )}
          actions={
            <>
              {account ? <BackUpNow owner={owner} policies={policyList} /> : null}
              {account && allowed("backups.archive.create") ? (
                <Button asChild variant="outline">
                  <Link
                    to={`${base}/archives${home.level === "server" ? `?account=${owner.id}` : ""}`}
                  >
                    <Package aria-hidden="true" />
                    {intl.formatMessage(m("backups.overview.archives"))}
                  </Link>
                </Button>
              ) : null}
              {needsSetup ? null : (
                <Button asChild>
                  <Link
                    to={`${base}/restore${account && home.level === "server" ? `?account=${owner.id}` : ""}`}
                  >
                    <History aria-hidden="true" />
                    {intl.formatMessage(m("backups.overview.restore"))}
                  </Link>
                </Button>
              )}
            </>
          }
        />
        {needsSetup ? (
          <SetUp
            hasKey={!!key?.exists}
            destinations={destinations.items.length}
            policies={policies.items.length}
          />
        ) : null}
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <StatTile
            icon={ArchiveRestore}
            label={intl.formatMessage(m("backups.overview.lastBackup"))}
            value={ov?.lastBackup ? f.relative(new Date(ov.lastBackup)) : f.none}
            delta={ov?.lastBackup ? f.dateTime(new Date(ov.lastBackup)) : undefined}
          />
          <StatTile
            icon={CalendarClock}
            label={intl.formatMessage(m("backups.overview.nextBackup"))}
            value={nextRun ? f.relative(nextRun) : f.none}
            delta={nextRun ? f.dateTime(nextRun) : undefined}
          />
          <StatTile
            icon={History}
            label={intl.formatMessage(m("backups.overview.policiesCount"))}
            value={f.number(policyList.length)}
          />
          {account ? (
            <StatTile
              icon={Package}
              label={intl.formatMessage(m("backups.overview.plan"))}
              value={ov?.plan?.name ?? f.none}
              delta={
                ov?.plan
                  ? ov.plan.backups.frequency === "none"
                    ? intl.formatMessage(m("backups.overview.planNone"))
                    : intl.formatMessage(frequencyMessages[ov.plan.backups.frequency])
                  : undefined
              }
            />
          ) : (
            <StatTile
              icon={KeyRound}
              label={intl.formatMessage(m("backups.overview.key"))}
              value={key?.exists ? (key.fingerprint ?? "") : f.none}
              delta={
                key?.rotationDue
                  ? intl.formatMessage(m("backups.overview.keyDue"))
                  : key?.exists
                    ? intl.formatMessage(m("backups.overview.keyAge"), { days: key.ageDays ?? 0 })
                    : undefined
              }
            />
          )}
        </div>
        {account || policies.items.length + destinations.items.length === 0 ? null : (
          <Section title={intl.formatMessage(m("backups.overview.attention"))}>
            <Attention policies={policies.items} destinations={destinations.items} />
          </Section>
        )}
        <Section
          title={intl.formatMessage(m("backups.overview.policies"))}
          description={
            account && ov?.plan
              ? intl.formatMessage(m("backups.overview.planHelp"), {
                  plan: ov.plan.name,
                  keeps: retentionText(intl, {
                    hourly: ov.plan.backups.keepHourly,
                    daily: ov.plan.backups.keepDaily,
                    weekly: ov.plan.backups.keepWeekly,
                    monthly: ov.plan.backups.keepMonthly,
                  }),
                })
              : undefined
          }
          actions={
            account ? null : (
              <Button asChild variant="link">
                <Link to={`${base}/policies`}>
                  {intl.formatMessage(m("backups.overview.allPolicies"))}
                </Link>
              </Button>
            )
          }
        >
          {policyList.length === 0 ? (
            <EmptyState
              icon={CalendarClock}
              title={intl.formatMessage(
                account ? m("backups.overview.notCovered") : m("backups.overview.noPolicies"),
              )}
              description={intl.formatMessage(
                account
                  ? m("backups.overview.notCoveredHelp")
                  : m("backups.overview.noPoliciesHelp"),
              )}
            />
          ) : (
            <CoverageTable policies={policyList} account={account} />
          )}
        </Section>
        {account || destinations.items.length === 0 ? null : (
          <Section
            title={intl.formatMessage(m("backups.overview.destinations"))}
            actions={
              <>
                <Button asChild variant="link">
                  <Link to={`${base}/tests`}>
                    {intl.formatMessage(m("backups.overview.tests"))}
                  </Link>
                </Button>
                <Button asChild variant="link">
                  <Link to={`${base}/destinations`}>
                    {intl.formatMessage(m("backups.overview.allDestinations"))}
                  </Link>
                </Button>
              </>
            }
          >
            <DestinationSummary destinations={destinations.items} />
          </Section>
        )}
        <Section
          title={intl.formatMessage(m("backups.overview.latest"))}
          actions={
            <Button asChild variant="link">
              <Link to={`${base}/restores`}>
                {intl.formatMessage(m("backups.overview.restores"))}
              </Link>
            </Button>
          }
        >
          {latest.length === 0 ? (
            <EmptyState
              icon={History}
              title={intl.formatMessage(m("backups.overview.noPoints"))}
              description={intl.formatMessage(m("backups.overview.noPointsHelp"))}
            />
          ) : (
            <PointList points={latest} label={intl.formatMessage(m("backups.overview.latest"))} />
          )}
        </Section>
        {account ? null : (
          <Section title={intl.formatMessage(m("backups.overview.more"))}>
            <ul className="grid gap-2 sm:grid-cols-2">
              {[
                {
                  to: `${base}/schedules`,
                  label: m("backups.overview.schedules"),
                  help: m("backups.overview.schedulesHelp"),
                },
                {
                  to: `${base}/replications`,
                  label: m("backups.overview.replications"),
                  help: m("backups.overview.replicationsHelp"),
                },
                {
                  to: `${base}/key`,
                  label: m("backups.overview.keyLink"),
                  help: m("backups.overview.keyLinkHelp"),
                },
                {
                  to: `${base}/server`,
                  label: m("backups.overview.server"),
                  help: m("backups.overview.serverHelp"),
                },
              ].map((l) => (
                <li key={l.to} className="rounded-lg border border-border p-4">
                  <Link to={l.to} className="font-medium hover:underline focus-visible:focus-ring">
                    {intl.formatMessage(l.label)}
                  </Link>
                  <p className="text-muted-foreground text-sm">{intl.formatMessage(l.help)}</p>
                </li>
              ))}
            </ul>
          </Section>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsOverview() {
  return (
    <BackupsScreen>
      <Overview />
    </BackupsScreen>
  );
}
