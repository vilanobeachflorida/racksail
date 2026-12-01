import { Link, useParams } from "@tanstack/react-router";
import { Pencil, Play, Plus, ShieldCheck } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { runAction } from "@/app/screens/resources/api";
import { ResourceForm } from "@/app/screens/resources/form";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { listCap, useResource, useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import type { Schemas } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { base } from "./api";
import { useSecurityChange } from "./change";
import { m } from "./ids";
import { Header, SecurityScreen } from "./parts";

type ScanSpec = Schemas["SecurityScanSpec"];
type ScanStatus = Schemas["SecurityScanStatus"];

function useScanKind(): {
  kind: Kind | undefined;
  kinds: readonly Kind[];
  error: unknown;
  refetch: () => void;
} {
  const kinds = useKinds();
  return {
    kind: kinds.data?.find((k) => k.name === "security.scan"),
    kinds: kinds.data ?? [],
    error: kinds.error,
    refetch: () => void kinds.refetch(),
  };
}

/** What a scan looks for, in a few words. */
function looksFor(intl: ReturnType<typeof useIntl>, spec: ScanSpec): string {
  return intl.formatMessage(m("security.scans.looks"), {
    shells: String(spec.webShells),
    malware: String(Boolean(spec.malware)),
  });
}

/** The scans: what each reads and looks for, when it runs, and how it last went. */
function Scans() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const { kind, error } = useScanKind();
  const list = useResourceList(kind);
  const change = useSecurityChange();
  const api = useApi();
  const run = (scan: Resource, name: string) => {
    if (!kind) {
      return;
    }
    change.start(
      intl.formatMessage(m("security.scans.runTitle"), { name }),
      intl.formatMessage(m("security.scans.runDescription")),
      { send: (options) => runAction(api, kind, scan.id, "run", undefined, options) },
    );
  };
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.scans"))}
        description={intl.formatMessage(m("security.scans.description"))}
        actions={
          can("security.scan.create") ? (
            <Button asChild>
              <Link to={`${base}/scans/new`}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("security.scans.add"))}
              </Link>
            </Button>
          ) : null
        }
      />
      {error || list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("security.loadFailed"))}
          error={errorMessage(intl, error ?? list.error)}
          onRetry={() => void list.refetch()}
        />
      ) : !kind || list.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : list.data.items.length === 0 ? (
        <EmptyState
          icon={ShieldCheck}
          title={intl.formatMessage(m("security.scans.empty"))}
          description={intl.formatMessage(m("security.scans.emptyHint"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("security.scans.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.scans.what"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.scans.when"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.scans.last"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.scans.open"))}</TableHead>
              <TableHead className="sr-only">{intl.formatMessage(m("security.actions"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.data.items.map((scan) => {
              const spec = scan.spec as ScanSpec;
              const status = (scan.status ?? {}) as ScanStatus;
              const last = status.last;
              return (
                <TableRow key={scan.id}>
                  <TableCell className="font-medium">{spec.name}</TableCell>
                  <TableCell>{looksFor(intl, spec)}</TableCell>
                  <TableCell>
                    {intl.formatMessage(m("security.scans.schedule"), {
                      schedule: spec.schedule,
                      hour: spec.hour ?? 0,
                      upload: String(spec.onUpload),
                    })}
                  </TableCell>
                  <TableCell>
                    {status.waiting ? (
                      <Badge variant="warning">
                        {intl.formatMessage(m("security.scans.waiting"))}
                      </Badge>
                    ) : last ? (
                      <span className="flex flex-wrap items-center gap-2">
                        <Badge
                          variant={
                            last.outcome === "ok"
                              ? "success"
                              : last.outcome === "found"
                                ? "danger"
                                : "warning"
                          }
                        >
                          {intl.formatMessage(m("security.runs.outcomeName"), {
                            outcome: last.outcome,
                            found: last.found,
                          })}
                        </Badge>
                        <span className="text-muted-foreground text-xs">
                          {f.dateTime(new Date(last.finished || last.started))}
                        </span>
                      </span>
                    ) : (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("security.scans.never"))}
                      </span>
                    )}
                  </TableCell>
                  <TableCell className="tabular-nums">{status.open ?? 0}</TableCell>
                  <TableCell>
                    <div className="flex flex-wrap justify-end gap-2">
                      {can("security.scan.run") ? (
                        <Button size="sm" variant="outline" onClick={() => run(scan, spec.name)}>
                          <Play aria-hidden="true" />
                          {intl.formatMessage(m("security.scans.run"))}
                        </Button>
                      ) : null}
                      {can("security.scan.update") ? (
                        <Button size="sm" variant="ghost" asChild>
                          <Link to={`${base}/scans/${encodeURIComponent(scan.id)}/edit`}>
                            <Pencil aria-hidden="true" />
                            {intl.formatMessage(m("security.scans.edit"))}
                          </Link>
                        </Button>
                      ) : null}
                    </div>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
      {list.data?.truncated ? (
        <Alert tone="info">
          {intl.formatMessage(m("security.scans.truncated"), { count: listCap })}
        </Alert>
      ) : null}
      {change.dialog}
    </>
  );
}

/** A new scan, or new settings for one, previewed before they apply. */
function ScanForm({ id }: { id?: string }) {
  const intl = useIntl();
  const { kind, kinds, error, refetch } = useScanKind();
  const resource = useResource(kind, id);
  const name = id ? (resource.data?.spec as ScanSpec | undefined)?.name : undefined;
  const title = id
    ? intl.formatMessage(m("security.scans.editTitle"), { name: name ?? "" })
    : intl.formatMessage(m("security.scans.add"));
  usePageTitle(title);
  if (error || resource.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("security.loadFailed"))}
        error={errorMessage(intl, error ?? resource.error)}
        headingLevel={1}
        onRetry={() => (error ? refetch() : void resource.refetch())}
      />
    );
  }
  if (!kind || (id && !resource.data)) {
    return <Skeleton className="h-64 w-full" />;
  }
  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="break-words font-semibold text-2xl">{title}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m("security.scans.formHelp"))}</p>
      </div>
      <Card>
        <CardContent>
          <ResourceForm
            kind={kind}
            kinds={kinds}
            {...(id && resource.data ? { resource: resource.data } : {})}
          />
        </CardContent>
      </Card>
    </div>
  );
}

export function SecurityScans() {
  return (
    <SecurityScreen>
      <Scans />
    </SecurityScreen>
  );
}

export function SecurityNewScan() {
  return (
    <SecurityScreen>
      <ScanForm />
    </SecurityScreen>
  );
}

export function SecurityEditScan() {
  const { scanId } = useParams({ strict: false }) as { scanId?: string };
  return (
    <SecurityScreen>
      <ScanForm {...(scanId ? { id: scanId } : {})} />
    </SecurityScreen>
  );
}
