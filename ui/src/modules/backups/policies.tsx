import { Link } from "@tanstack/react-router";
import { CalendarClock, Plus } from "lucide-react";
import type { IntlShape } from "react-intl";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { base, list, type Target, useDestinations, usePolicies } from "./api";
import { m } from "./ids";
import {
  BackupsScreen,
  frequencyMessages,
  Gate,
  OutcomeDot,
  retentionText,
  ScreenHeader,
} from "./parts";

/** What a policy, schedule or replication takes, in words. */
export function targetText(intl: IntlShape, t: Target | undefined): string {
  const parts: string[] = [];
  if (t?.server) {
    parts.push(intl.formatMessage(m("backups.target.server")));
  }
  if (t?.allAccounts) {
    parts.push(intl.formatMessage(m("backups.target.allAccounts")));
  }
  const plans = list(t?.plans).length;
  if (plans > 0) {
    parts.push(intl.formatMessage(m("backups.target.plans"), { count: plans }));
  }
  const accounts = list(t?.accounts).length;
  if (accounts > 0) {
    parts.push(intl.formatMessage(m("backups.target.accounts"), { count: accounts }));
  }
  const resources = list(t?.resources).length;
  if (resources > 0) {
    parts.push(intl.formatMessage(m("backups.target.resources"), { count: resources }));
  }
  const paths = list(t?.paths).length;
  if (paths > 0) {
    parts.push(intl.formatMessage(m("backups.target.paths"), { count: paths }));
  }
  return parts.length > 0
    ? intl.formatList(parts)
    : intl.formatMessage(m("backups.target.nothing"));
}

function Policies() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const policies = usePolicies();
  const destinations = useDestinations();
  const names = new Map(destinations.items.map((d) => [d.id, d.spec.name]));
  const items = [...policies.items].sort((a, b) => a.spec.name.localeCompare(b.spec.name));
  const canCreate = allowed("backups.policy.create");
  return (
    <Gate
      pending={policies.pending}
      error={policies.error}
      failed={intl.formatMessage(m("backups.policies.failed"))}
      onRetry={() => void policies.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.policies.title"))}
          description={intl.formatMessage(m("backups.policies.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
          actions={
            canCreate && items.length > 0 ? (
              <Button asChild>
                <Link to={`${base}/policies/new`}>
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(m("backups.policies.new"))}
                </Link>
              </Button>
            ) : null
          }
        />
        {items.length === 0 ? (
          <EmptyState
            icon={CalendarClock}
            title={intl.formatMessage(m("backups.overview.noPolicies"))}
            description={intl.formatMessage(m("backups.overview.noPoliciesHelp"))}
            action={
              canCreate ? (
                <Button asChild>
                  <Link to={`${base}/policies/new`}>
                    <Plus aria-hidden="true" />
                    {intl.formatMessage(m("backups.policies.new"))}
                  </Link>
                </Button>
              ) : null
            }
          />
        ) : (
          <Table aria-label={intl.formatMessage(m("backups.policies.title"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("backups.col.policy"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.what"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.often"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.where"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.last"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.lastSuccess"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((p) => (
                <TableRow key={p.id}>
                  <TableCell>
                    <span className="flex flex-col gap-1">
                      <Link
                        to={`${base}/policies/${p.id}`}
                        className="font-medium hover:underline focus-visible:focus-ring"
                      >
                        {p.spec.name}
                      </Link>
                      {p.spec.paused ? (
                        <Badge variant="outline">
                          {intl.formatMessage(m("backups.policy.paused"))}
                        </Badge>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell>{targetText(intl, p.spec.target)}</TableCell>
                  <TableCell>
                    <span className="flex flex-col">
                      <span>{intl.formatMessage(frequencyMessages[p.spec.frequency])}</span>
                      <span className="text-muted-foreground text-xs">
                        {retentionText(intl, p.spec.keep)}
                      </span>
                    </span>
                  </TableCell>
                  <TableCell>
                    {intl.formatList(list(p.spec.destinations).map((d) => names.get(d) ?? d))}
                  </TableCell>
                  <TableCell>
                    <OutcomeDot outcome={p.status?.last?.outcome} />
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {p.status?.lastSuccess ? f.relative(new Date(p.status.lastSuccess)) : f.none}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsPolicies() {
  return (
    <BackupsScreen>
      <Policies />
    </BackupsScreen>
  );
}
