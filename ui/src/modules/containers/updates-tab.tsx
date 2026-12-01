import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCw, RotateCcw, Upload } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { containersKey, getUpdates, workloadOf } from "./api";
import { ProblemAlert } from "./components";
import { messages as m } from "./messages";
import {
  type AppSpec,
  type AppStatus,
  type StackSpec,
  type StackStatus,
  shortDigest,
  type UpdateCheck,
} from "./model";

/** A digest in small type, whole for people who copy it. */
function Digest({ digest }: { digest: string | undefined }) {
  if (!digest) {
    return <span className="text-muted-foreground">-</span>;
  }
  return (
    <code className="font-mono text-xs" title={digest} translate="no">
      {shortDigest(digest)}
    </code>
  );
}

/**
 * Whether newer images are out for an app or a stack's services, as the
 * last check found or as the registries say now, with updating and
 * rolling back, which go through the change preview like every change.
 */
export default function UpdatesTab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const kinds = useKinds();
  const changes = useResourceChanges();
  const [checkError, setCheckError] = useState<unknown>(null);
  const [checking, setChecking] = useState(false);
  const workload = workloadOf(kind);
  const key = [...containersKey, "updates", resource.id];
  const updates = useQuery({
    queryKey: key,
    queryFn: () => getUpdates(api, workload, resource.id, false),
  });
  const own = kinds.data?.find((k) => k.name === kind);
  const action = (name: string) => own?.actions?.find((a) => a.name === name);
  const update = action("apply_update");
  const rollBack = action("roll_back");
  const status = resource.status as (AppStatus & StackStatus) | null;
  const previous =
    workload === "apps"
      ? (status?.image?.previous ?? [])
      : (status?.services ?? []).flatMap((s) =>
          (s.image?.previous ?? []).map((d) => `${s.name}: ${shortDigest(d)}`),
        );
  const pinned =
    workload === "apps"
      ? ((resource.spec as AppSpec | null)?.digest ?? "")
      : (Object.values((resource.spec as StackSpec | null)?.digests ?? {})[0] ?? "");
  const check = async () => {
    setChecking(true);
    setCheckError(null);
    try {
      queryClient.setQueryData(key, await getUpdates(api, workload, resource.id, true));
    } catch (err) {
      setCheckError(err);
    } finally {
      setChecking(false);
    }
  };
  const rows: UpdateCheck[] = updates.data?.updates ?? [];
  const waiting = rows.some((r) => r.available);
  return (
    <div className="flex flex-col gap-4">
      {updates.data ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(updates.data.snapshots ? m.updatesSnapshot : m.updatesNoSnapshot)}
        </p>
      ) : null}
      {pinned ? (
        <Alert tone="info">
          {intl.formatMessage(m.updatesPinned, { digest: shortDigest(pinned) })}
        </Alert>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" disabled={checking} onClick={() => void check()}>
          <RefreshCw aria-hidden="true" />
          {intl.formatMessage(checking ? m.updatesChecking : m.updatesCheck)}
        </Button>
        {update && own && allowed(`${kind}.${update.name}`) ? (
          <Button
            aria-haspopup="dialog"
            type="button"
            variant={waiting ? "default" : "outline"}
            onClick={() => changes.launch({ kind: own, resources: [resource], action: update })}
          >
            <Upload aria-hidden="true" />
            {intl.formatMessage(m.updatesUpdate)}
          </Button>
        ) : null}
        {rollBack && own && allowed(`${kind}.${rollBack.name}`) && previous.length > 0 ? (
          <Button
            aria-haspopup="dialog"
            type="button"
            variant="outline"
            onClick={() => changes.launch({ kind: own, resources: [resource], action: rollBack })}
          >
            <RotateCcw aria-hidden="true" />
            {intl.formatMessage(m.updatesRollBack)}
          </Button>
        ) : null}
      </div>
      {checkError ? <ProblemAlert error={checkError} /> : null}
      {updates.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : updates.isError ? (
        <ErrorState
          title={intl.formatMessage(m.updatesLoadFailed)}
          error={updates.error}
          onRetry={() => void updates.refetch()}
        />
      ) : (
        <Table aria-label={intl.formatMessage(m.updatesTitle)}>
          <TableHeader>
            <TableRow>
              {workload === "stacks" ? (
                <TableHead>{intl.formatMessage(m.colService)}</TableHead>
              ) : null}
              <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
              <TableHead>{intl.formatMessage(m.updatesDigest)}</TableHead>
              <TableHead>{intl.formatMessage(m.updatesLatest)}</TableHead>
              <TableHead>{intl.formatMessage(m.colStatus)}</TableHead>
              <TableHead>{intl.formatMessage(m.updatesChecked)}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((r) => (
              <TableRow key={`${r.service ?? ""}:${r.image}`}>
                {workload === "stacks" ? (
                  <TableCell className="font-medium" translate="no">
                    {r.service}
                  </TableCell>
                ) : null}
                <TableCell className="font-mono text-xs" translate="no">
                  {r.image}
                </TableCell>
                <TableCell>
                  <Digest digest={r.current} />
                </TableCell>
                <TableCell>
                  <Digest digest={r.latest} />
                </TableCell>
                <TableCell>
                  {r.error ? (
                    <span className="text-danger text-sm">
                      {intl.formatMessage(m.updatesFailed, { error: r.error })}
                    </span>
                  ) : r.available ? (
                    <Badge variant="info">{intl.formatMessage(m.updatesAvailable)}</Badge>
                  ) : r.latest ? (
                    <Badge variant="success">{intl.formatMessage(m.updatesCurrent)}</Badge>
                  ) : (
                    <span className="text-muted-foreground text-sm">
                      {intl.formatMessage(m.updatesNever)}
                    </span>
                  )}
                </TableCell>
                <TableCell className="text-muted-foreground text-sm">
                  {r.latest || r.error ? format.relative(new Date(r.checkedAt)) : null}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      <div className="flex flex-col gap-1">
        <h3 className="font-medium text-sm">{intl.formatMessage(m.updatesPrevious)}</h3>
        {previous.length > 0 ? (
          <ul className="flex flex-col gap-1">
            {previous.map((p) => (
              <li key={p}>
                <code className="font-mono text-xs" translate="no">
                  {workload === "apps" ? shortDigest(p) : p}
                </code>
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.updatesNoPrevious)}</p>
        )}
      </div>
      {changes.dialog}
    </div>
  );
}
