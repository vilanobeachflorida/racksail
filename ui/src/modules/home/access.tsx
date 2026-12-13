import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { UserCheck, UserX } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { useChangeTracker } from "@/app/changes/tracker";
import { type Grant, getUser, type UserSpec, updateUser } from "@/app/identity/api";
import { useStepUp } from "@/app/identity/step-up";
import { usePermission } from "@/app/modules";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ChangePreview } from "@/design/components/change-preview";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert } from "@/design/components/ui/display";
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
import type { ChangeSet } from "@/lib/changes";
import { errorMessage } from "@/lib/errors";
import type { ResourceContext } from "@/modules/types";
import { type Person, useAccess } from "./api";
import { HomeMessages } from "./catalog";
import { m } from "./parts";

/**
 * A person's grants with an app given to them: a collaborator's grant on
 * the app alone with the permission to use it. Taking it away takes the
 * permission from their grants on the app, and the grants made only for
 * it with it, so what else they were given on the app stays.
 */
export function grantsWith(
  grants: readonly Grant[],
  app: string,
  permission: string,
  give: boolean,
): Grant[] {
  if (give) {
    return [
      ...grants,
      { role: "collaborator", scope: { level: "server" }, object: app, permissions: [permission] },
    ];
  }
  return grants.flatMap((g): Grant[] => {
    if (g.object !== app || !(g.permissions ?? []).includes(permission)) {
      return [g];
    }
    const rest = (g.permissions ?? []).filter((p) => p !== permission);
    if (rest.length === 0 && g.role === "collaborator") {
      return [];
    }
    const { permissions: _, ...others } = g;
    return [rest.length > 0 ? { ...others, permissions: rest } : others];
  });
}

/** Giving someone an app, or taking it away, as a change of their user. */
interface Giving {
  person: Person;
  give: boolean;
}

/**
 * The change of a person's user that gives them the app or takes it away:
 * previewed first, then applied, asking them to confirm it's them when
 * the panel wants that for changes of users.
 */
function GiveDialog({
  app,
  appName,
  permission,
  giving,
  onClose,
}: {
  app: string;
  appName: string;
  permission: string;
  giving: Giving;
  onClose: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const tracker = useChangeTracker();
  const labels = useKindLabels();
  const { guard } = useStepUp();
  const [preview, setPreview] = useState<ChangeSet | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [applying, setApplying] = useState(false);
  // The user as the preview read them, so applying changes what it showed.
  const planned = useRef<{ revision: number; spec: UserSpec } | null>(null);
  const { person, give } = giving;
  useEffect(() => {
    let live = true;
    (async () => {
      const user = await getUser(api, person.user);
      const spec = {
        ...user.spec,
        grants: grantsWith(user.spec.grants ?? [], app, permission, give),
      };
      planned.current = { revision: user.revision, spec };
      return updateUser(api, person.user, user.revision, spec, true);
    })().then(
      (cs) => live && setPreview(cs as unknown as ChangeSet),
      (e: unknown) => live && setError(e),
    );
    return () => {
      live = false;
    };
  }, [api, app, permission, person.user, give]);
  const apply = async () => {
    const plan = planned.current;
    if (!plan) {
      return;
    }
    setApplying(true);
    setError(null);
    try {
      const applied = await guard(() =>
        updateUser(api, person.user, plan.revision, plan.spec, false),
      );
      tracker.track(applied as unknown as ChangeSet);
      await queryClient.invalidateQueries({ queryKey: ["home", "access", app] });
      onClose();
    } catch (e) {
      setError(e);
    } finally {
      setApplying(false);
    }
  };
  const who = person.name || person.username;
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(give ? m("home.access.giveTitle") : m("home.access.takeTitle"), {
              person: who,
              app: appName,
            })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(give ? m("home.access.giveHelp") : m("home.access.takeHelp"), {
              person: who,
              permission,
            })}
          </DialogDescription>
        </DialogHeader>
        {error ? <Alert tone="danger">{errorMessage(intl, error)}</Alert> : null}
        {preview ? (
          <ChangePreview
            changeSet={preview}
            kindLabel={labels.kind}
            actionLabel={labels.action}
            resourceName={labels.resourceName}
            resourceLabel={labels.resourceLabel}
            sourceLabel={labels.source}
            onApply={apply}
            onCancel={onClose}
            applying={applying}
          />
        ) : error ? null : (
          <Skeleton className="h-32 w-full" />
        )}
      </DialogContent>
    </Dialog>
  );
}

/**
 * Who may use an app behind sign-in or sign in to an OpenID Connect app:
 * everyone whose role reaches the whole server, and those it was given to
 * with a grant on the app, which can be given and taken away here.
 */
function Access({ resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const access = useAccess(resource.id);
  const [giving, setGiving] = useState<Giving | null>(null);
  if (access.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (access.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.access.failed"))}
        error={access.error}
        onRetry={() => void access.refetch()}
      />
    );
  }
  const people = access.data.people ?? [];
  const permission = access.data.permission;
  const appName = (resource.spec as { name?: string } | undefined)?.name ?? resource.id;
  const manage = allowed("core.user.update");
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm">{intl.formatMessage(m("home.access.lead"), { permission })}</p>
      {people.length === 0 ? (
        <EmptyState title={intl.formatMessage(m("home.access.none"))} />
      ) : null}
      {people.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.access.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.access.person"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.access.access"))}</TableHead>
              {manage ? (
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("home.access.actions"))}</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {people.map((p) => (
              <TableRow key={p.user}>
                <TableCell>
                  <Link
                    to={`/users/${encodeURIComponent(p.user)}`}
                    className="font-medium hover:underline"
                  >
                    {p.name || p.username}
                  </Link>
                  {p.name ? <span className="ms-2 text-muted-foreground">{p.username}</span> : null}
                </TableCell>
                <TableCell>
                  <StatusDot
                    status={p.disabled ? "off" : p.access === "none" ? "unknown" : "ok"}
                    label={intl.formatMessage(
                      p.disabled
                        ? m("home.access.disabled")
                        : p.access === "admin"
                          ? m("home.access.admin")
                          : p.access === "granted"
                            ? m("home.access.granted")
                            : m("home.access.noAccess"),
                    )}
                  />
                </TableCell>
                {manage ? (
                  <TableCell className="text-end">
                    {p.access === "none" ? (
                      <Button
                        aria-haspopup="dialog"
                        variant="outline"
                        size="sm"
                        aria-label={intl.formatMessage(m("home.access.giveTo"), {
                          person: p.name || p.username,
                        })}
                        onClick={() => setGiving({ person: p, give: true })}
                      >
                        <UserCheck aria-hidden="true" />
                        {intl.formatMessage(m("home.access.give"))}
                      </Button>
                    ) : null}
                    {p.access === "granted" ? (
                      <Button
                        aria-haspopup="dialog"
                        variant="ghost"
                        size="sm"
                        aria-label={intl.formatMessage(m("home.access.takeFrom"), {
                          person: p.name || p.username,
                        })}
                        onClick={() => setGiving({ person: p, give: false })}
                      >
                        <UserX aria-hidden="true" />
                        {intl.formatMessage(m("home.access.take"))}
                      </Button>
                    ) : null}
                  </TableCell>
                ) : null}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
      {giving ? (
        <GiveDialog
          key={`${giving.person.user}/${giving.give}`}
          app={resource.id}
          appName={appName}
          permission={permission}
          giving={giving}
          onClose={() => setGiving(null)}
        />
      ) : null}
    </div>
  );
}

export default function AccessTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Access {...props} />
    </HomeMessages>
  );
}
