import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Container, Pencil, Trash2 } from "lucide-react";
import type { ReactNode } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { kindPath, resourcePath, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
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
import { containersKey, listImages, useEngines } from "./api";
import { ContainersScreen } from "./i18n";
import { messages as m } from "./messages";
import { type EngineSpec, type EngineView, engineKind } from "./model";

/** An engine in words: the server's Docker Engine or Podman, or an account's own Podman by its user. */
function engineName(intl: IntlShape, engine: EngineView): string {
  return engine.account
    ? intl.formatMessage(m.engineAccount, {
        account: engine.engine.split(":")[1] || engine.account,
      })
    : intl.formatMessage(m.engineRuntimeName, { runtime: engine.runtime });
}

function Engines() {
  const intl = useIntl();
  const engines = useEngines();
  if (engines.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (engines.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.engineFailed)}
        error={engines.error}
        onRetry={() => void engines.refetch()}
      />
    );
  }
  return (
    <Table aria-label={intl.formatMessage(m.engineEngines)}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m.colEngine)}</TableHead>
          <TableHead>{intl.formatMessage(m.colState)}</TableHead>
          <TableHead>{intl.formatMessage(m.colVersion)}</TableHead>
          <TableHead>{intl.formatMessage(m.colContainers)}</TableHead>
          <TableHead>{intl.formatMessage(m.colImages)}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {engines.data.map((e) => (
          <TableRow key={e.engine}>
            <TableCell className="font-medium">{engineName(intl, e)}</TableCell>
            <TableCell>
              <StatusDot
                status={e.running ? "ok" : "off"}
                label={intl.formatMessage(m.engineRunning, { running: String(e.running) })}
              />
            </TableCell>
            <TableCell translate="no">{e.info?.version ?? ""}</TableCell>
            <TableCell>{e.running ? (e.info?.containers ?? 0) : ""}</TableCell>
            <TableCell>{e.running ? (e.info?.images ?? 0) : ""}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function Images({ onPrune }: { onPrune: (() => void) | undefined }) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const images = useQuery({
    queryKey: [...containersKey, "images"],
    queryFn: () => listImages(api),
  });
  if (images.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (images.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.engineFailed)}
        error={images.error}
        onRetry={() => void images.refetch()}
      />
    );
  }
  const list = images.data.images;
  return (
    <div className="flex flex-col gap-3">
      {onPrune ? (
        <Button type="button" variant="outline" className="self-start" onClick={onPrune}>
          <Trash2 aria-hidden="true" />
          {intl.formatMessage(m.enginePrune)}
        </Button>
      ) : null}
      {list.length === 0 ? (
        <EmptyState
          icon={Container}
          title={intl.formatMessage(m.engineNoImages)}
          description={intl.formatMessage(m.engineNoImagesHelp)}
        />
      ) : (
        <Table aria-label={intl.formatMessage(m.engineImages)}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
              <TableHead>{intl.formatMessage(m.colSize)}</TableHead>
              <TableHead>{intl.formatMessage(m.colBuilt)}</TableHead>
              <TableHead>{intl.formatMessage(m.colUsedBy)}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.map((img) => (
              <TableRow key={img.id}>
                <TableCell className="font-mono text-xs" translate="no">
                  {(img.repoTags ?? []).join(", ") || img.id.slice(0, 19)}
                </TableCell>
                <TableCell>{format.bytes(img.sizeBytes)}</TableCell>
                <TableCell className="text-muted-foreground text-sm">
                  {img.created ? format.date(new Date(img.created)) : null}
                </TableCell>
                <TableCell>
                  {img.usedBy?.length ? (
                    <span translate="no">{img.usedBy.join(", ")}</span>
                  ) : img.keptBy?.length ? (
                    <span className="text-muted-foreground text-sm">
                      {intl.formatMessage(m.engineKept, { names: img.keptBy.join(", ") })}
                    </span>
                  ) : (
                    <Badge variant="outline">{intl.formatMessage(m.engineUnused)}</Badge>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="contents">
      <dt className="font-medium text-muted-foreground text-sm">{term}</dt>
      <dd className="min-w-0 text-sm">{children}</dd>
    </div>
  );
}

function EngineSettings() {
  const intl = useIntl();
  const allowed = usePermission();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === engineKind);
  const list = useResourceList(kind);
  const changes = useResourceChanges();
  if (kinds.isPending || (kind && list.isPending)) {
    return <ScreenSkeleton />;
  }
  const engine = list.data?.items[0];
  const spec = (engine?.spec ?? {}) as EngineSpec;
  const prune = kind?.actions?.find((a) => a.name === "prune");
  const hours = spec.noUpdateChecks ? 0 : (spec.updateCheckHours ?? 12);
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m.settingsEngine)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m.settingsEngineHelp)}</p>
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m.engineSettings)}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {engine ? (
            <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[minmax(10rem,auto)_1fr]">
              <Fact term={intl.formatMessage(m.engineRuntime)}>
                <span className="flex flex-col gap-0.5">
                  <span>
                    {intl.formatMessage(m.engineRuntimeName, { runtime: spec.runtime ?? "docker" })}
                  </span>
                  <span className="text-muted-foreground text-xs">
                    {intl.formatMessage(m.engineRuntimeFixed)}
                  </span>
                </span>
              </Fact>
              <Fact term={intl.formatMessage(m.engineDataPath)}>
                {spec.dataPath ? (
                  <code className="font-mono text-xs" translate="no">
                    {spec.dataPath}
                  </code>
                ) : (
                  intl.formatMessage(m.engineSystemDisk)
                )}
              </Fact>
              <Fact term={intl.formatMessage(m.engineLogs)}>
                {intl.formatMessage(m.engineLogsValue, {
                  files: spec.logMaxFiles || 3,
                  size: spec.logMaxSizeMB || 10,
                })}
              </Fact>
              <Fact term={intl.formatMessage(m.engineChecks)}>
                {intl.formatMessage(m.engineChecksValue, { hours })}
              </Fact>
              <Fact term={intl.formatMessage(m.engineWindow)}>
                <span translate="no">{spec.updateWindow || "03:00-05:00"}</span>
              </Fact>
            </dl>
          ) : (
            <div className="flex flex-col gap-1">
              <p className="font-medium">{intl.formatMessage(m.engineDefaults)}</p>
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m.engineDefaultsHelp)}
              </p>
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m.engineRuntimeFixed)}
              </p>
            </div>
          )}
          {kind && engine && allowed(`${engineKind}.update`) ? (
            <Button asChild variant="outline" className="self-start">
              <Link to={`${resourcePath(kind, engine.id)}/edit`}>
                <Pencil aria-hidden="true" />
                {intl.formatMessage(m.engineChange)}
              </Link>
            </Button>
          ) : kind && !engine && allowed(`${engineKind}.create`) ? (
            <Button asChild variant="outline" className="self-start">
              <Link to={`${kindPath(kind)}/new`}>
                <Pencil aria-hidden="true" />
                {intl.formatMessage(m.engineSetUp)}
              </Link>
            </Button>
          ) : null}
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m.engineEngines)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Engines />
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m.engineImages)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Images
            onPrune={
              kind && engine && prune && allowed(`${engineKind}.prune`)
                ? () => changes.launch({ kind, resources: [engine], action: prune })
                : undefined
            }
          />
        </CardContent>
      </Card>
      {changes.dialog}
    </div>
  );
}

/** Settings · Containers · Container engine: how the server runs containers, its engines and images. */
export default function EnginePage() {
  return (
    <ContainersScreen>
      <EngineSettings />
    </ContainersScreen>
  );
}
