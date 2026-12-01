import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Pause, Pencil, Play, Trash2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction, updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import {
  Badge,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  base,
  kindNames,
  list,
  type PolicySpec,
  type PolicyStatus,
  type RunRecord,
  useDestinations,
  useOne,
  useRuns,
} from "./api";
import { m } from "./ids";
import {
  BackupsScreen,
  Fact,
  Facts,
  frequencyMessages,
  Gate,
  OutcomeDot,
  retentionText,
  ScreenHeader,
  Section,
  useBackupsChange,
} from "./parts";
import { targetText } from "./policies";

/** The backups a policy ran, newest first, with how each went at every destination. */
export function RunTable({ runs, label }: { runs: readonly RunRecord[]; label: string }) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("backups.col.started"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.outcome"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.added"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.where"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {runs.map((r) => (
          <TableRow key={r.id}>
            <TableCell className="tabular-nums">
              <span className="flex flex-col">
                <span>{f.dateTime(new Date(r.started))}</span>
                <span className="text-muted-foreground text-xs">
                  {joinDetails(intl, [
                    intl.formatMessage(frequencyMessages[r.frequency]),
                    r.manual && intl.formatMessage(m("backups.run.manual")),
                    r.finished &&
                      f.duration(
                        (new Date(r.finished).getTime() - new Date(r.started).getTime()) / 1000,
                      ),
                  ])}
                </span>
              </span>
            </TableCell>
            <TableCell>
              <span className="flex flex-col gap-1">
                <OutcomeDot outcome={r.outcome} />
                {r.message ? (
                  <span className="text-muted-foreground text-xs">{r.message}</span>
                ) : null}
              </span>
            </TableCell>
            <TableCell className="tabular-nums">
              <span className="flex flex-col">
                <span>{f.bytes(r.addedBytes ?? 0)}</span>
                <span className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("backups.run.read"), {
                    size: f.bytes(r.processedBytes ?? 0),
                  })}
                </span>
              </span>
            </TableCell>
            <TableCell>
              <ul className="flex flex-col gap-1">
                {list(r.destinations).map((d) => (
                  <li key={d.destination} className="flex flex-col gap-0.5">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">{d.name}</span>
                      <OutcomeDot outcome={d.outcome} />
                    </span>
                    {list(d.problems).length > 0 ? (
                      <Collapsible>
                        <CollapsibleTrigger className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("backups.run.problems"), {
                            count: list(d.problems).length,
                          })}
                        </CollapsibleTrigger>
                        <CollapsibleContent>
                          <ul className="list-disc ps-5 text-muted-foreground text-xs">
                            {list(d.problems).map((p) => (
                              <li key={p} className="break-all">
                                {p}
                              </li>
                            ))}
                          </ul>
                        </CollapsibleContent>
                      </Collapsible>
                    ) : null}
                  </li>
                ))}
              </ul>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function PolicyScreen() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { id } = useParams({ strict: false }) as { id?: string };
  const policy = useOne<PolicySpec, PolicyStatus>(kindNames.policy, id);
  const destinations = useDestinations();
  const runs = useRuns(id);
  const change = useBackupsChange();
  const p = policy.item;
  const kind = policy.kind;
  const names = new Map(destinations.items.map((d) => [d.id, d.spec.name]));
  return (
    <Gate
      pending={policy.pending}
      error={policy.error}
      failed={intl.formatMessage(m("backups.policy.failed"))}
      onRetry={() => void policy.refetch()}
    >
      {p && kind ? (
        <div className="mx-auto flex max-w-6xl flex-col gap-6">
          <ScreenHeader
            title={p.spec.name}
            description={p.spec.description || targetText(intl, p.spec.target)}
            back={{
              to: `${base}/policies`,
              label: intl.formatMessage(m("backups.policies.title")),
            }}
            badges={
              p.spec.paused ? (
                <Badge variant="outline">{intl.formatMessage(m("backups.policy.paused"))}</Badge>
              ) : null
            }
            actions={
              <>
                {allowed("backups.policy.update") ? (
                  <>
                    <Button asChild variant="outline">
                      <Link to={`${base}/policies/${p.id}/edit`}>
                        <Pencil aria-hidden="true" />
                        {intl.formatMessage(m("backups.policy.edit"))}
                      </Link>
                    </Button>
                    <Button
                      aria-haspopup="dialog"
                      variant="outline"
                      onClick={() =>
                        change.launch({
                          title: intl.formatMessage(
                            p.spec.paused
                              ? m("backups.policy.resumeTitle")
                              : m("backups.policy.pauseTitle"),
                            { name: p.spec.name },
                          ),
                          send: (options) =>
                            updateResource(
                              api,
                              kind,
                              p.id,
                              {
                                spec: { ...p.spec, paused: !p.spec.paused },
                                revision: p.resource.revision,
                              },
                              options,
                            ),
                        })
                      }
                    >
                      {p.spec.paused ? <Play aria-hidden="true" /> : <Pause aria-hidden="true" />}
                      {intl.formatMessage(
                        p.spec.paused ? m("backups.policy.resume") : m("backups.policy.pause"),
                      )}
                    </Button>
                  </>
                ) : null}
                {allowed("backups.policy.delete") ? (
                  <Button
                    aria-haspopup="dialog"
                    variant="outline"
                    onClick={() =>
                      change.launch({
                        title: intl.formatMessage(m("backups.policy.deleteTitle"), {
                          name: p.spec.name,
                        }),
                        description: intl.formatMessage(m("backups.policy.deleteHelp")),
                        confirmText: p.spec.name,
                        send: (options) =>
                          deleteResource(api, kind, p.id, p.resource.revision, options),
                        onApplied: () => void navigate({ to: `${base}/policies` }),
                      })
                    }
                  >
                    <Trash2 aria-hidden="true" />
                    {intl.formatMessage(m("backups.policy.delete"))}
                  </Button>
                ) : null}
                {allowed("backups.policy.run") ? (
                  <Button
                    aria-haspopup="dialog"
                    onClick={() =>
                      change.launch({
                        title: intl.formatMessage(m("backups.policy.runTitle"), {
                          name: p.spec.name,
                        }),
                        description: intl.formatMessage(m("backups.policy.runHelp")),
                        keep: true,
                        send: (options) => runAction(api, kind, p.id, "run", undefined, options),
                        onApplied: () => void runs.refetch(),
                      })
                    }
                  >
                    <Play aria-hidden="true" />
                    {intl.formatMessage(m("backups.policy.run"))}
                  </Button>
                ) : null}
              </>
            }
          />
          <Facts label={intl.formatMessage(m("backups.policy.facts"))}>
            <Fact label={intl.formatMessage(m("backups.col.what"))}>
              {targetText(intl, p.spec.target)}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.often"))}>
              {intl.formatMessage(frequencyMessages[p.spec.frequency])}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.keeps"))}>
              {retentionText(intl, p.spec.keep)}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.where"))}>
              {intl.formatList(list(p.spec.destinations).map((d) => names.get(d) ?? d))}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.policy.plans"))}>
              {intl.formatMessage(
                p.spec.followPlans ? m("backups.policy.plansYes") : m("backups.policy.plansNo"),
              )}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.policy.accounts"))}>
              {f.number(p.status?.accounts ?? 0)}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.next"))}>
              {p.spec.paused
                ? f.none
                : Object.values(p.status?.next ?? {})
                    .map((t) => new Date(t).getTime())
                    .sort((a, b) => a - b)
                    .slice(0, 1)
                    .map((t) => f.dateTime(t))
                    .join("") || f.none}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.lastSuccess"))}>
              {p.status?.lastSuccess ? f.dateTime(new Date(p.status.lastSuccess)) : f.none}
            </Fact>
          </Facts>
          <Section title={intl.formatMessage(m("backups.policy.runs"))}>
            {list(runs.data?.runs).length === 0 ? (
              <EmptyState
                title={intl.formatMessage(m("backups.policy.noRuns"))}
                description={intl.formatMessage(m("backups.policy.noRunsHelp"))}
              />
            ) : (
              <RunTable
                runs={list(runs.data?.runs)}
                label={intl.formatMessage(m("backups.policy.runs"))}
              />
            )}
          </Section>
          {change.dialog}
        </div>
      ) : null}
    </Gate>
  );
}

export default function BackupsPolicy() {
  return (
    <BackupsScreen>
      <PolicyScreen />
    </BackupsScreen>
  );
}
