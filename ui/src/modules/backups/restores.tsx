import { Link } from "@tanstack/react-router";
import { History, RotateCcw, Trash2, Undo2 } from "lucide-react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, deleteResource, runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { EmptyState, type Status, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { base, list, type RestoreJob, type RestoreSpec, useRestores } from "./api";
import { m } from "./ids";
import { BackupsScreen, Gate, PathText, ScreenHeader, useBackupsChange } from "./parts";

const stateStatus: Record<string, Status> = {
  pending: "pending",
  running: "pending",
  done: "ok",
  failed: "error",
};

/** Where a restore is, as a dot with its word. */
function RestoreState({ restore }: { restore: RestoreJob }) {
  const intl = useIntl();
  const state = restore.status?.state ?? "pending";
  const words = {
    pending: m("backups.restores.pending"),
    running: m("backups.restores.running"),
    done: m("backups.restores.done"),
    failed: m("backups.restores.failedState"),
  } as const;
  return (
    <StatusDot status={stateStatus[state] ?? "unknown"} label={intl.formatMessage(words[state])} />
  );
}

/**
 * What a restore that is done didn't put back: what its restore point lacks,
 * or what is still there and it was to leave.
 */
function NotRestored({ paths, message }: { paths: string[]; message: MessageDescriptor }) {
  const intl = useIntl();
  const named = paths.slice(0, 3);
  if (named.length === 0) {
    return null;
  }
  return (
    <span className="break-all text-muted-foreground text-xs">
      {intl.formatMessage(message, {
        paths: intl.formatList(named, { type: "unit" }),
        more: paths.length - named.length,
      })}
    </span>
  );
}

/** What a restore puts back, in words. */
function restoreWhat(intl: ReturnType<typeof useIntl>, spec: RestoreSpec): string {
  const parts: string[] = [];
  const paths = list(spec.paths).length;
  const resources = list(spec.resources).length;
  if (resources > 0) {
    parts.push(intl.formatMessage(m("backups.target.resources"), { count: resources }));
  }
  if (paths > 0) {
    parts.push(intl.formatMessage(m("backups.restores.paths"), { count: paths }));
  }
  return intl.formatList(parts);
}

function Restores() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const restores = useRestores();
  const change = useBackupsChange();
  const items = [...restores.items].sort((a, b) =>
    b.resource.createdAt.localeCompare(a.resource.createdAt),
  );
  // What a restore replaced was snapshotted first: putting it back restores
  // every path of that snapshot in place.
  const putBack = async (r: RestoreJob) => {
    const kind = restores.kind;
    const point = r.status?.snapshot;
    if (!kind || !point) {
      return;
    }
    let paths: string[];
    try {
      const before = await unwrap(
        api.GET("/api/v1/backups/points/{point}", { params: { path: { point } } }),
      );
      paths = list(before.paths);
    } catch (error) {
      toast.error(errorMessage(intl, error));
      return;
    }
    const spec: RestoreSpec = {
      point,
      paths,
      replace: true,
      description: intl.formatMessage(m("backups.restores.putBackWhy")),
    };
    const scope = r.resource.scope.id
      ? { level: r.resource.scope.level, id: r.resource.scope.id }
      : { level: "server" };
    change.launch({
      title: intl.formatMessage(m("backups.restores.putBackTitle")),
      description: intl.formatMessage(m("backups.restores.putBackHelp")),
      send: (options) => createResource(api, kind, { spec, scope }, options),
    });
  };
  // One that failed is tried again for what isn't back yet, or forgotten.
  const tryAgain = (r: RestoreJob) => {
    const kind = restores.kind;
    if (kind) {
      change.launch({
        title: intl.formatMessage(m("backups.restores.againTitle")),
        description: intl.formatMessage(m("backups.restores.againHelp")),
        send: (options) => runAction(api, kind, r.id, "retry", undefined, options),
      });
    }
  };
  const forget = (r: RestoreJob) => {
    const kind = restores.kind;
    if (kind) {
      change.launch({
        title: intl.formatMessage(m("backups.restores.deleteTitle")),
        description: intl.formatMessage(m("backups.restores.deleteHelp")),
        send: (options) => deleteResource(api, kind, r.id, r.resource.revision, options),
      });
    }
  };
  return (
    <Gate
      pending={restores.pending}
      error={restores.error}
      failed={intl.formatMessage(m("backups.restores.failed"))}
      onRetry={() => void restores.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.restores.title"))}
          description={intl.formatMessage(m("backups.restores.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
          actions={
            <Button asChild>
              <Link to={`${base}/restore`}>
                <History aria-hidden="true" />
                {intl.formatMessage(m("backups.overview.restore"))}
              </Link>
            </Button>
          }
        />
        {items.length === 0 ? (
          <EmptyState
            icon={History}
            title={intl.formatMessage(m("backups.restores.empty"))}
            description={intl.formatMessage(m("backups.restores.emptyHelp"))}
          />
        ) : (
          <Table aria-label={intl.formatMessage(m("backups.restores.title"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("backups.col.started"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.restores.what"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.state"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.restores.brought"))}</TableHead>
                <TableHead>
                  <span className="sr-only">
                    {intl.formatMessage(m("backups.restores.actions"))}
                  </span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((r) => (
                <TableRow key={r.id}>
                  <TableCell className="tabular-nums">
                    <span className="flex flex-col">
                      <span>{f.dateTime(new Date(r.status?.started ?? r.resource.createdAt))}</span>
                      {r.spec.description ? (
                        <span className="text-muted-foreground text-xs">{r.spec.description}</span>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell>
                    <span className="flex flex-col gap-0.5">
                      <span>{restoreWhat(intl, r.spec)}</span>
                      {r.spec.to ? (
                        <span className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("backups.restores.into"))}{" "}
                          <PathText path={r.spec.to} className="text-xs" />
                        </span>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell>
                    <span className="flex flex-col gap-1">
                      <RestoreState restore={r} />
                      {r.status?.error ? (
                        <span className="text-muted-foreground text-xs">{r.status.error}</span>
                      ) : null}
                      {r.status?.state === "done" ? (
                        <>
                          <NotRestored
                            paths={list(r.status.lacking)}
                            message={m("backups.restores.lacking")}
                          />
                          <NotRestored
                            paths={list(r.status.kept)}
                            message={m("backups.restores.kept")}
                          />
                        </>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {r.status?.state === "done" || r.status?.files
                      ? intl.formatMessage(m("backups.tests.files"), {
                          count: r.status.files ?? 0,
                          size: f.bytes(r.status.bytes ?? 0),
                        })
                      : f.none}
                  </TableCell>
                  <TableCell>
                    <span className="flex flex-wrap justify-end gap-2">
                      {r.status?.job ? (
                        <Button asChild size="sm" variant="ghost">
                          <Link to={`/jobs/${r.status.job}`}>
                            {intl.formatMessage(m("backups.restores.log"))}
                          </Link>
                        </Button>
                      ) : null}
                      {r.status?.state === "failed" && allowed("backups.restore.delete") ? (
                        <Button size="sm" variant="ghost" onClick={() => forget(r)}>
                          <Trash2 aria-hidden="true" />
                          {intl.formatMessage(m("backups.restores.delete"))}
                        </Button>
                      ) : null}
                      {(r.status?.state === "done" || r.status?.state === "failed") &&
                      r.status.snapshot &&
                      allowed("backups.restore.create") ? (
                        <Button size="sm" variant="outline" onClick={() => void putBack(r)}>
                          <Undo2 aria-hidden="true" />
                          {intl.formatMessage(m("backups.restores.putBack"))}
                        </Button>
                      ) : null}
                      {r.status?.state === "failed" && allowed("backups.restore.retry") ? (
                        <Button size="sm" variant="outline" onClick={() => tryAgain(r)}>
                          <RotateCcw aria-hidden="true" />
                          {intl.formatMessage(m("backups.restores.again"))}
                        </Button>
                      ) : null}
                    </span>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {change.dialog}
      </div>
    </Gate>
  );
}

export default function BackupsRestores() {
  return (
    <BackupsScreen>
      <Restores />
    </BackupsScreen>
  );
}
