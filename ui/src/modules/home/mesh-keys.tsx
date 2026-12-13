import { useQueryClient } from "@tanstack/react-query";
import { KeyRound } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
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
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  createMeshKey,
  expireMeshKey,
  type MeshKey,
  type MeshUserSpec,
  type MeshUserStatus,
  type NewMeshKey,
  partsOf,
  useMeshKeys,
} from "./api";
import { HomeMessages } from "./catalog";
import { m, ShownOnce } from "./parts";

/** How long a new key works for, in hours, unless the person says otherwise. */
const defaultHours = 24;

/**
 * A mesh user's pre-auth keys, which devices join the mesh network with:
 * those Headscale has, by their first characters, making one, shown once
 * with the command that joins a device, and expiring one.
 */
function Keys({ resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const { spec, status } = partsOf<MeshUserSpec, MeshUserStatus>(resource);
  const keys = useMeshKeys(resource.id);
  const [hours, setHours] = useState(String(defaultHours));
  const [reusable, setReusable] = useState(false);
  const [ephemeral, setEphemeral] = useState(false);
  const [making, setMaking] = useState(false);
  const [made, setMade] = useState<NewMeshKey | null>(null);
  const [expiring, setExpiring] = useState<MeshKey | null>(null);
  const reusableId = useId();
  const ephemeralId = useId();
  const manage = allowed("home.mesh_user.keys");
  const refresh = () =>
    void queryClient.invalidateQueries({ queryKey: ["home", "mesh-users", resource.id, "keys"] });
  const n = Number(hours);
  const badHours = !Number.isInteger(n) || n < 1 || n > 8760;
  if (made?.key) {
    return (
      <ShownOnce
        title={intl.formatMessage(m("home.keys.made"), { user: spec.name })}
        text={made.command ?? made.key.key}
        note={intl.formatMessage(m("home.keys.madeHelp"), {
          expires: made.key.expires ? format.dateTime(new Date(made.key.expires)) : "",
        })}
        onDone={() => setMade(null)}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {!status.headscaleId ? (
        <Alert tone="info">{intl.formatMessage(m("home.keys.notReady"))}</Alert>
      ) : null}
      {keys.isPending ? <Skeleton className="h-24 w-full" /> : null}
      {keys.isError ? (
        <ErrorState
          title={intl.formatMessage(m("home.keys.failed"))}
          error={keys.error}
          onRetry={() => void keys.refetch()}
        />
      ) : null}
      {keys.data && keys.data.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.keys.none"))}
          description={intl.formatMessage(m("home.keys.noneHelp"))}
        />
      ) : null}
      {keys.data && keys.data.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.keys.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.keys.key"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.keys.kind"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.keys.expires"))}</TableHead>
              {manage ? (
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("home.mesh.actions"))}</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {keys.data.map((key) => {
              const expired = key.expires ? new Date(key.expires).getTime() <= Date.now() : false;
              return (
                <TableRow key={key.id}>
                  <TableCell className="font-mono" translate="no">
                    {key.prefix}…
                  </TableCell>
                  <TableCell>
                    {intl.formatList(
                      [
                        key.reusable
                          ? intl.formatMessage(m("home.keys.reusable"))
                          : intl.formatMessage(m("home.keys.single")),
                        key.ephemeral ? intl.formatMessage(m("home.keys.ephemeral")) : null,
                        key.used ? intl.formatMessage(m("home.keys.used")) : null,
                      ].filter((word): word is string => word !== null),
                      { type: "unit" },
                    )}
                  </TableCell>
                  <TableCell>
                    {expired
                      ? intl.formatMessage(m("home.keys.expired"))
                      : key.expires
                        ? format.relative(new Date(key.expires))
                        : ""}
                  </TableCell>
                  {manage ? (
                    <TableCell className="text-end">
                      {!expired ? (
                        <Button
                          aria-haspopup="dialog"
                          variant="ghost"
                          size="sm"
                          onClick={() => setExpiring(key)}
                        >
                          {intl.formatMessage(m("home.keys.expire"))}
                        </Button>
                      ) : null}
                    </TableCell>
                  ) : null}
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      ) : null}
      {manage ? (
        <Card aria-labelledby="home-new-key">
          <CardHeader>
            <CardTitle id="home-new-key">{intl.formatMessage(m("home.keys.new"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <Form
              className="flex max-w-md flex-col gap-3"
              onSubmit={async (event) => {
                event.preventDefault();
                if (badHours) {
                  return;
                }
                setMaking(true);
                try {
                  setMade(await createMeshKey(api, resource.id, { hours: n, reusable, ephemeral }));
                  refresh();
                } catch (error) {
                  toast.error(errorMessage(intl, error));
                } finally {
                  setMaking(false);
                }
              }}
            >
              <Field
                label={intl.formatMessage(m("home.keys.hours"))}
                description={intl.formatMessage(m("home.keys.hoursHelp"))}
                {...(hours !== "" && badHours
                  ? { error: intl.formatMessage(m("home.keys.badHours")) }
                  : {})}
              >
                {(control) => (
                  <Input
                    {...control}
                    type="number"
                    min={1}
                    max={8760}
                    value={hours}
                    onChange={(e) => setHours(e.target.value)}
                  />
                )}
              </Field>
              <div className="flex items-center gap-2">
                <Checkbox
                  id={reusableId}
                  checked={reusable}
                  onCheckedChange={(v) => setReusable(v === true)}
                />
                <Label htmlFor={reusableId}>
                  {intl.formatMessage(m("home.keys.makeReusable"))}
                </Label>
              </div>
              <div className="flex items-center gap-2">
                <Checkbox
                  id={ephemeralId}
                  checked={ephemeral}
                  onCheckedChange={(v) => setEphemeral(v === true)}
                />
                <Label htmlFor={ephemeralId}>
                  {intl.formatMessage(m("home.keys.makeEphemeral"))}
                </Label>
              </div>
              <Button
                type="submit"
                className="self-start"
                busy={making}
                disabled={badHours || !status.headscaleId}
              >
                <KeyRound aria-hidden="true" />
                {intl.formatMessage(m("home.keys.submit"))}
              </Button>
            </Form>
          </CardContent>
        </Card>
      ) : null}
      {expiring ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setExpiring(null);
            }
          }}
          title={intl.formatMessage(m("home.keys.expireTitle"), { key: expiring.prefix })}
          description={intl.formatMessage(m("home.keys.expireHelp"))}
          confirmLabel={intl.formatMessage(m("home.keys.expire"))}
          onConfirm={async () => {
            try {
              await expireMeshKey(api, resource.id, expiring.id, {
                idempotencyKey: newIdempotencyKey(),
              });
              toast.success(
                intl.formatMessage(m("home.keys.expiredNow"), { key: expiring.prefix }),
              );
              refresh();
            } catch (error) {
              toast.error(errorMessage(intl, error));
            }
          }}
        />
      ) : null}
    </div>
  );
}

export default function MeshKeysTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Keys {...props} />
    </HomeMessages>
  );
}
