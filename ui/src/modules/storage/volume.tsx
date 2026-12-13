import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Camera, History, Pencil, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { DialogFooter } from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { EmptyState } from "@/design/components/ui/states";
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
import { type Sender, useStorageChange } from "./change";
import {
  kindNames,
  ownerLabel,
  useOne,
  useOwnerKeeps,
  usePools,
  type VolumeSpec,
  type VolumeStatus,
} from "./data";
import { m } from "./ids";
import { base, Fact, Facts, Gate, ScreenHeader, Section, StorageScreen } from "./parts";
import { purposeMessages, VolumeSpace } from "./volumes";

const snapshotName = /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$/;

/** Asks for a snapshot's name, which can be left empty for the time. */
function SnapshotForm({
  send,
  preview,
  busy,
}: {
  send: (name: string) => Sender;
  preview: (send: Sender) => void;
  busy: boolean;
}) {
  const intl = useIntl();
  const [name, setName] = useState("");
  const valid = name === "" || snapshotName.test(name);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (valid) {
      preview(send(name));
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Field
        label={intl.formatMessage(m("storage.snapshot.name"))}
        description={intl.formatMessage(m("storage.snapshot.nameHelp"))}
        error={valid ? undefined : intl.formatMessage(m("storage.snapshot.nameInvalid"))}
      >
        <Input value={name} onChange={(e) => setName(e.target.value)} autoComplete="off" />
      </Field>
      <DialogFooter>
        <Button type="submit" busy={busy} disabled={!valid}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

function VolumeDetail() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { volumeId } = useParams({ strict: false }) as { volumeId?: string };
  const one = useOne<VolumeSpec, VolumeStatus>(kindNames.volume, volumeId);
  const pools = usePools();
  const change = useStorageChange();
  const volume = one.item;
  const kind = one.kind;
  const owner = volume?.resource.labels?.[ownerLabel];
  // What the volume was made for lets it go when it is deleted; until then
  // the volume isn't deleted from under it.
  const held = useOwnerKeeps(owner) === true;
  if (!volume || !kind) {
    return (
      <Gate
        pending={one.pending}
        error={one.error}
        failed={intl.formatMessage(m("storage.volume.failed"))}
        onRetry={() => void one.refetch()}
      >
        {null}
      </Gate>
    );
  }
  const spec = volume.spec;
  const s = volume.status;
  const pool = pools.items.find((p) => p.id === spec.pool);
  const snapshots = pool ? pool.spec.type === "zfs" || pool.spec.type === "btrfs" : false;
  const canAct = allowed("storage.volume.update");
  const act =
    (action: string, input: unknown): Sender =>
    (options) =>
      runAction(api, kind, volume.id, action, input, options);
  const snapshot = () =>
    change.launch({
      title: intl.formatMessage(m("storage.snapshot.takeTitle"), { volume: spec.name }),
      description: intl.formatMessage(m("storage.snapshot.takeHelp")),
      form: (preview, busy) => (
        <SnapshotForm
          busy={busy}
          preview={(send) => preview(send)}
          send={(name) => act("snapshot", name ? { name } : {})}
        />
      ),
    });
  const restore = (name: string) =>
    change.launch({
      title: intl.formatMessage(m("storage.snapshot.restoreTitle"), {
        volume: spec.name,
        snapshot: name,
      }),
      description: intl.formatMessage(m("storage.snapshot.restoreHelp")),
      send: act("restore_snapshot", { name, confirm: spec.name }),
      confirmText: spec.name,
    });
  const drop = (name: string) =>
    change.launch({
      title: intl.formatMessage(m("storage.snapshot.deleteTitle"), { snapshot: name }),
      description: intl.formatMessage(m("storage.snapshot.deleteHelp")),
      send: act("delete_snapshot", { name }),
      confirmText: name,
    });
  const deleteHelp = spec.existing
    ? m("storage.volume.deleteExistingHelp")
    : m("storage.volume.deleteHelp");
  const remove = () =>
    change.launch({
      title: intl.formatMessage(m("storage.volume.deleteTitle"), { volume: spec.name }),
      description: intl.formatMessage(deleteHelp),
      send: (options) => deleteResource(api, kind, volume.id, volume.resource.revision, options),
      confirmText: spec.name,
      onApplied: () => void navigate({ to: `${base}/volumes` }),
    });
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <ScreenHeader
        back={{ to: `${base}/volumes`, label: intl.formatMessage(m("storage.volumes.title")) }}
        title={spec.name}
        description={s?.path ?? ""}
        badges={
          <>
            <Badge variant="outline">{intl.formatMessage(purposeMessages[spec.purpose])}</Badge>
            {spec.kept ? (
              <Badge variant="warning">{intl.formatMessage(m("storage.volume.kept"))}</Badge>
            ) : null}
          </>
        }
        actions={
          canAct ? (
            <Button asChild variant="outline">
              <Link to={`${base}/volumes/${volume.id}/edit`}>
                <Pencil aria-hidden="true" />
                {intl.formatMessage(m("storage.volume.edit"))}
              </Link>
            </Button>
          ) : null
        }
      />
      {spec.kept ? (
        <Alert tone="warning" title={intl.formatMessage(m("storage.volume.keptTitle"))}>
          {intl.formatMessage(m("storage.volume.keptHelp"), { owner: spec.keptFrom ?? "" })}
        </Alert>
      ) : null}
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("storage.volume.facts"))}</CardTitle>
        </CardHeader>
        <CardContent>
          <Facts>
            <Fact label={intl.formatMessage(m("storage.volumes.col.pool"))}>
              <Link
                to={`${base}/pools/${spec.pool}`}
                className="hover:underline focus-visible:focus-ring"
              >
                {pool?.spec.name ?? spec.pool}
              </Link>
            </Fact>
            <Fact label={intl.formatMessage(m("storage.volumes.col.space"))}>
              <VolumeSpace volume={volume} />
            </Fact>
            <Fact label={intl.formatMessage(m("storage.volume.quota"))}>
              {spec.quotaBytes
                ? f.bytes(spec.quotaBytes)
                : intl.formatMessage(m("storage.volume.noQuota"))}
            </Fact>
            {s?.dataset ? (
              <Fact label={intl.formatMessage(m("storage.volume.dataset"))}>
                <span className="font-mono text-xs">{s.dataset}</span>
              </Fact>
            ) : null}
            {owner ? (
              <Fact label={intl.formatMessage(m("storage.volume.owner"))}>
                <span className="font-mono text-xs">{owner}</span>
              </Fact>
            ) : null}
          </Facts>
        </CardContent>
      </Card>
      <Section
        title={intl.formatMessage(m("storage.snapshot.title"))}
        description={intl.formatMessage(
          snapshots ? m("storage.snapshot.help") : m("storage.snapshot.unsupported"),
        )}
        actions={
          canAct && snapshots ? (
            <Button variant="outline" onClick={snapshot}>
              <Camera aria-hidden="true" />
              {intl.formatMessage(m("storage.snapshot.take"))}
            </Button>
          ) : null
        }
      >
        {(s?.snapshots ?? []).length === 0 ? (
          snapshots ? (
            <EmptyState icon={Camera} title={intl.formatMessage(m("storage.snapshot.empty"))} />
          ) : null
        ) : (
          <Table aria-label={intl.formatMessage(m("storage.snapshot.title"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("storage.snapshot.name"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.snapshot.created"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.snapshot.size"))}</TableHead>
                <TableHead>
                  <span className="sr-only">
                    {intl.formatMessage(m("storage.disks.col.actions"))}
                  </span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(s?.snapshots ?? []).map((snap) => (
                <TableRow key={snap.name}>
                  <TableCell className="font-mono text-xs">{snap.name}</TableCell>
                  <TableCell>{snap.created ? f.dateTime(new Date(snap.created)) : ""}</TableCell>
                  <TableCell className="tabular-nums">
                    {snap.sizeBytes ? f.bytes(snap.sizeBytes) : ""}
                  </TableCell>
                  <TableCell className="text-end">
                    {canAct ? (
                      <span className="inline-flex gap-2">
                        <Button size="sm" variant="outline" onClick={() => restore(snap.name)}>
                          <History aria-hidden="true" />
                          {intl.formatMessage(m("storage.snapshot.restore"))}
                        </Button>
                        <Button size="sm" variant="ghost" onClick={() => drop(snap.name)}>
                          {intl.formatMessage(m("storage.snapshot.delete"))}
                        </Button>
                      </span>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      {allowed("storage.volume.delete") ? (
        <Section
          title={intl.formatMessage(m("storage.danger.title"))}
          className="critical-area rounded-lg border p-4"
        >
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex max-w-xl flex-col gap-0.5">
              <p className="font-medium">{intl.formatMessage(m("storage.volume.delete"))}</p>
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(held ? m("storage.volume.deleteOwnedHelp") : deleteHelp)}
              </p>
            </div>
            {held ? null : (
              <Button variant="critical" onClick={remove}>
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("storage.volume.delete"))}
              </Button>
            )}
          </div>
        </Section>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function VolumeScreen() {
  return (
    <StorageScreen>
      <VolumeDetail />
    </StorageScreen>
  );
}
