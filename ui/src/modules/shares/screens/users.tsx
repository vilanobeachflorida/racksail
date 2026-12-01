import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { ArrowLeft, KeyRound, LockOpen, MoreHorizontal, Plus, UserPlus, Users } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import {
  accountName,
  asResource,
  kindNames,
  ownerScope,
  paths,
  type ShareGroup,
  type ShareUser,
  sameScope,
  useOwners,
  useShareGroups,
  useShareKinds,
  useShareUsers,
} from "../api";
import { m, OwnerField, Section, useChange, withScreenMessages } from "../parts";

const namePattern = /^[a-z][a-z0-9._-]{0,16}$/;
const reservedNames = ["root", "nobody", "guest", "admin", "administrator"];

/**
 * When the lockout that keeps a share user out after too many wrong
 * passwords ends, while one does; Samba's own lockouts end by themselves
 * and aren't shown.
 */
function lockedUntil(user: ShareUser, now = Date.now()): Date | undefined {
  const until = user.status?.lockedUntil ? new Date(user.status.lockedUntil) : undefined;
  return until && until.getTime() > now ? until : undefined;
}

/** Whether a share user may sign in, in a word and a color. */
function UserState({ user }: { user: ShareUser }) {
  const intl = useIntl();
  const until = lockedUntil(user);
  let status: Status = "ok";
  let label = intl.formatMessage(m("shares.users.on"));
  if (user.spec.disabled) {
    status = "off";
    label = intl.formatMessage(m("shares.users.off"));
  } else if (user.status?.suspended) {
    status = "off";
    label = intl.formatMessage(m("shares.users.suspended"));
  } else if (until) {
    status = "warning";
    label = intl.formatMessage(m("shares.users.lockedOut"), {
      until: intl.formatDate(until, { dateStyle: "medium", timeStyle: "short" }),
    });
  } else if (user.status?.phase === "failed") {
    status = "error";
    label = intl.formatMessage(m("shares.users.failing"));
  }
  return <StatusDot status={status} label={label} />;
}

/** The share users and groups: who signs in to shares, and who is let in together. */
function UsersScreen() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useShareKinds();
  const users = useShareUsers();
  const groups = useShareGroups();
  const changes = useResourceChanges();
  const change = useChange();
  const owners = useOwners();
  const navigate = useNavigate();
  // The form that adds a share user is open while the address says so, so
  // the command that adds one opens it from anywhere.
  const search = useSearch({ strict: false }) as { add?: unknown };
  const adding = search.add === "user";
  const setAdding = (open: boolean) =>
    void navigate({ to: paths.users, search: open ? { add: "user" } : {}, replace: true });
  const [addingGroup, setAddingGroup] = useState(false);
  const [password, setPassword] = useState<ShareUser | null>(null);
  const [membership, setMembership] = useState<ShareUser | null>(null);

  if (kinds.isError) {
    return (
      <ErrorState
        className="mx-auto max-w-4xl"
        title={intl.formatMessage(m("shares.users.failed"))}
        error={kinds.error}
        onRetry={kinds.refetch}
      />
    );
  }
  const groupName = (id: string) => groups.groups.find((g) => g.id === id)?.spec.name ?? id;
  const unlockAction = kinds.user?.actions?.find((a) => a.name === "unlock");
  // Lets a share user locked out after too many wrong passwords sign in
  // again at once, over SMB and WebDAV.
  const unlock = (u: ShareUser) =>
    kinds.user &&
    unlockAction &&
    changes.launch({ kind: kinds.user, resources: [asResource(u)], action: unlockAction });
  // Whose a share user or group is, when the person sees more than their own.
  const ownedBy = (scope: ShareUser["scope"]) =>
    owners.choose && scope?.level === "account" ? (
      <Badge variant="neutral">
        {intl.formatMessage(m("shares.users.ownedBy"), {
          name: accountName(
            owners.accounts.find((a) => a.id === scope.id),
            scope.id,
          ),
        })}
      </Badge>
    ) : null;
  const toggle = (u: ShareUser) => {
    const kind = kinds.user;
    if (!kind) {
      return;
    }
    const spec = { ...u.spec, disabled: !u.spec.disabled };
    change.start(
      intl.formatMessage(
        m(u.spec.disabled ? "shares.users.turnOnTitle" : "shares.users.turnOffTitle"),
        {
          name: u.spec.name,
        },
      ),
      undefined,
      {
        send: (options) => updateResource(api, kind, u.id, { spec, revision: u.revision }, options),
      },
    );
  };
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-8">
      <header className="flex flex-col gap-3">
        <Link
          activeOptions={{ exact: true }}
          to={paths.shares}
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m("shares.users.back"))}
        </Link>
        <div className="flex flex-wrap items-end justify-between gap-4">
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl">
              {intl.formatMessage(m("shares.users.title"))}
            </h1>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("shares.users.description"))}
            </p>
          </div>
          {allowed(`${kindNames.user}.create`) ? (
            <Button onClick={() => setAdding(true)}>
              <UserPlus aria-hidden="true" />
              {intl.formatMessage(m("shares.users.add"))}
            </Button>
          ) : null}
        </div>
      </header>

      <Section title={intl.formatMessage(m("shares.users.people"))}>
        {users.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : users.isError ? (
          <ErrorState
            title={intl.formatMessage(m("shares.users.failed"))}
            error={users.error}
            onRetry={() => void users.refetch()}
          />
        ) : users.users.length === 0 ? (
          <EmptyState
            icon={Users}
            title={intl.formatMessage(m("shares.users.empty"))}
            description={intl.formatMessage(m("shares.users.emptyHelp"))}
          />
        ) : (
          <Card>
            <CardContent className="flex flex-col divide-y divide-border">
              {users.users.map((u) => (
                <div key={u.id} className="flex flex-wrap items-center gap-3 py-3">
                  <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="font-medium" translate="no">
                        {u.spec.name}
                      </span>
                      {u.spec.fullName ? (
                        <span className="text-muted-foreground text-sm">{u.spec.fullName}</span>
                      ) : null}
                      {ownedBy(u.scope)}
                    </span>
                    <span className="flex flex-wrap gap-1">
                      {(u.spec.groups ?? []).map((g) => (
                        <Badge key={g} variant="outline">
                          {groupName(g)}
                        </Badge>
                      ))}
                    </span>
                  </div>
                  <UserState user={u} />
                  {lockedUntil(u) && unlockAction && allowed(`${kindNames.user}.unlock`) ? (
                    <Button variant="outline" size="sm" onClick={() => unlock(u)}>
                      <LockOpen aria-hidden="true" />
                      {intl.formatMessage(m("shares.users.unlock"))}
                    </Button>
                  ) : null}
                  {kinds.user ? (
                    <UserMenu
                      user={u}
                      may={(p) => allowed(`${kindNames.user}.${p}`)}
                      onPassword={() => setPassword(u)}
                      onGroups={() => setMembership(u)}
                      onToggle={() => toggle(u)}
                      {...(unlockAction ? { onUnlock: () => unlock(u) } : {})}
                      onDelete={() =>
                        kinds.user &&
                        changes.launch({ kind: kinds.user, resources: [asResource(u)] })
                      }
                    />
                  ) : null}
                </div>
              ))}
            </CardContent>
          </Card>
        )}
      </Section>

      <Section
        title={intl.formatMessage(m("shares.groups.title"))}
        description={intl.formatMessage(m("shares.groups.description"))}
        actions={
          allowed(`${kindNames.group}.create`) ? (
            <Button variant="outline" size="sm" onClick={() => setAddingGroup(true)}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("shares.groups.add"))}
            </Button>
          ) : null
        }
      >
        {groups.isPending ? (
          <Skeleton className="h-20 w-full" />
        ) : groups.groups.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("shares.groups.empty"))}
          </p>
        ) : (
          <ul className="flex flex-col gap-2">
            {groups.groups.map((g) => (
              <li
                key={g.id}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-card px-4 py-3"
              >
                <span className="flex min-w-0 flex-col gap-0.5">
                  <span className="flex flex-wrap items-center gap-2">
                    <span className="font-medium" translate="no">
                      {g.spec.name}
                    </span>
                    {ownedBy(g.scope)}
                  </span>
                  <span className="text-muted-foreground text-sm">
                    {g.spec.description ||
                      intl.formatMessage(m("shares.groups.members"), {
                        count: users.users.filter((u) => (u.spec.groups ?? []).includes(g.id))
                          .length,
                      })}
                  </span>
                </span>
                {allowed(`${kindNames.group}.delete`) && groups.kind ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() =>
                      groups.kind &&
                      changes.launch({ kind: groups.kind, resources: [asResource(g)] })
                    }
                  >
                    {intl.formatMessage(m("shares.groups.delete"))}
                  </Button>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </Section>

      {adding && kinds.user && allowed(`${kindNames.user}.create`) ? (
        <AddUser
          kind={kinds.user}
          groups={groups.groups}
          onClose={() => setAdding(false)}
          start={change.start}
        />
      ) : null}
      {addingGroup && kinds.group ? (
        <AddGroup kind={kinds.group} onClose={() => setAddingGroup(false)} start={change.start} />
      ) : null}
      {password && kinds.user ? (
        <SetPassword
          kind={kinds.user}
          user={password}
          onClose={() => setPassword(null)}
          start={change.start}
        />
      ) : null}
      {membership && kinds.user ? (
        <Membership
          kind={kinds.user}
          user={membership}
          groups={groups.groups}
          onClose={() => setMembership(null)}
          start={change.start}
        />
      ) : null}
      {change.dialog}
      {changes.dialog}
    </div>
  );
}

type Start = ReturnType<typeof useChange>["start"];

/** What else can be done with a share user, out of the way of the screen's main action. */
function UserMenu({
  user,
  may,
  onPassword,
  onGroups,
  onToggle,
  onUnlock,
  onDelete,
}: {
  user: ShareUser;
  may: (permission: string) => boolean;
  onPassword: () => void;
  onGroups: () => void;
  onToggle: () => void;
  /** Ends a lockout, which Samba's never show, so it is always offered. */
  onUnlock?: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={intl.formatMessage(m("shares.users.more"), { name: user.spec.name })}
        >
          <MoreHorizontal aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {may("update") ? (
          <>
            <DropdownMenuItem onSelect={onPassword}>
              <KeyRound aria-hidden="true" />
              {intl.formatMessage(m("shares.users.setPassword"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={onGroups}>
              {intl.formatMessage(m("shares.users.editGroups"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={onToggle}>
              {intl.formatMessage(
                m(user.spec.disabled ? "shares.users.turnOn" : "shares.users.turnOff"),
              )}
            </DropdownMenuItem>
          </>
        ) : null}
        {onUnlock && may("unlock") ? (
          <DropdownMenuItem onSelect={onUnlock}>
            <LockOpen aria-hidden="true" />
            {intl.formatMessage(m("shares.users.unlock"))}
          </DropdownMenuItem>
        ) : null}
        {may("delete") ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem className="text-danger" onSelect={onDelete}>
              {intl.formatMessage(m("shares.users.delete"))}
            </DropdownMenuItem>
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** A new password and its repeat, which must match. */
function PasswordFields({
  value,
  repeat,
  onValue,
  onRepeat,
}: {
  value: string;
  repeat: string;
  onValue: (v: string) => void;
  onRepeat: (v: string) => void;
}) {
  const intl = useIntl();
  return (
    <>
      <Field
        label={intl.formatMessage(m("shares.users.password"))}
        description={intl.formatMessage(m("shares.users.passwordHelp"))}
        error={passwordProblem(value, intl)}
      >
        {(control) => (
          <Input
            {...control}
            type="password"
            autoComplete="new-password"
            value={value}
            maxLength={72}
            onChange={(e) => onValue(e.target.value)}
          />
        )}
      </Field>
      <Field
        label={intl.formatMessage(m("shares.users.repeat"))}
        error={
          repeat && repeat !== value ? intl.formatMessage(m("shares.users.mismatch")) : undefined
        }
      >
        {(control) => (
          <Input
            {...control}
            type="password"
            autoComplete="new-password"
            value={repeat}
            maxLength={72}
            onChange={(e) => onRepeat(e.target.value)}
          />
        )}
      </Field>
    </>
  );
}

/**
 * The most a password may take: bcrypt, which signs people in to the
 * WebDAV server, reads no more than 72 bytes of it.
 */
const maxPasswordBytes = 72;

const passwordBytes = (value: string) => new TextEncoder().encode(value).length;

/** What is wrong with a password, as the server would say it. */
function passwordProblem(value: string, intl: ReturnType<typeof useIntl>) {
  if (!value) {
    return undefined;
  }
  if ([...value].length < 8) {
    return intl.formatMessage(m("shares.users.passwordShort"));
  }
  if (passwordBytes(value) > maxPasswordBytes) {
    return intl.formatMessage(m("shares.users.passwordLong"));
  }
  return undefined;
}

const passwordOK = (value: string, repeat: string) =>
  [...value].length >= 8 && passwordBytes(value) <= maxPasswordBytes && value === repeat;

function AddUser({
  kind,
  groups,
  onClose,
  start,
}: {
  kind: Kind;
  groups: ShareGroup[];
  onClose: () => void;
  start: Start;
}) {
  const intl = useIntl();
  const api = useApi();
  const owners = useOwners();
  const [owner, setOwner] = useState("");
  const [name, setName] = useState("");
  const [fullName, setFullName] = useState("");
  const [pw, setPw] = useState("");
  const [repeat, setRepeat] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const account = owner || owners.only;
  const ownGroups = groups.filter((g) => sameScope(g.scope, ownerScope(account)));
  const nameError =
    name && (!namePattern.test(name) || reservedNames.includes(name))
      ? intl.formatMessage(m("shares.users.nameInvalid"))
      : undefined;
  const ready = name !== "" && !nameError && passwordOK(pw, repeat);
  return (
    <Dialog open onOpenChange={(open) => (open ? null : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(m("shares.users.addTitle"))}</DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("shares.users.addDescription"))}
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          {owners.choose ? (
            <OwnerField
              value={owner}
              accounts={owners.accounts}
              description={intl.formatMessage(m("shares.users.ownerHelp"))}
              onChange={(next) => {
                setOwner(next);
                setChosen([]);
              }}
            />
          ) : null}
          <Field
            label={intl.formatMessage(m("shares.users.name"))}
            description={intl.formatMessage(m("shares.users.nameHelp"))}
            error={nameError}
          >
            {(control) => (
              <Input
                {...control}
                value={name}
                autoComplete="off"
                spellCheck={false}
                translate="no"
                onChange={(e) => setName(e.target.value.trim().toLowerCase())}
              />
            )}
          </Field>
          <Field label={intl.formatMessage(m("shares.users.fullName"))}>
            {(control) => (
              <Input
                {...control}
                value={fullName}
                maxLength={100}
                onChange={(e) => setFullName(e.target.value)}
              />
            )}
          </Field>
          <PasswordFields value={pw} repeat={repeat} onValue={setPw} onRepeat={setRepeat} />
          {ownGroups.length > 0 ? (
            <GroupChoices groups={ownGroups} chosen={chosen} onChange={setChosen} />
          ) : null}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {intl.formatMessage(m("shares.cancel"))}
          </Button>
          <Button
            disabled={!ready}
            onClick={() => {
              const spec = {
                name,
                ...(fullName.trim() ? { fullName: fullName.trim() } : {}),
                groups: chosen,
              };
              onClose();
              start(intl.formatMessage(m("shares.users.addChange"), { name }), undefined, {
                carriesSecrets: true,
                send: (options) =>
                  createResource(
                    api,
                    kind,
                    {
                      spec,
                      secrets: { password: pw },
                      ...(account ? { scope: ownerScope(account) } : {}),
                    },
                    options,
                  ),
              });
            }}
          >
            {intl.formatMessage(m("shares.users.addButton"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function SetPassword({
  kind,
  user,
  onClose,
  start,
}: {
  kind: Kind;
  user: ShareUser;
  onClose: () => void;
  start: Start;
}) {
  const intl = useIntl();
  const api = useApi();
  const [pw, setPw] = useState("");
  const [repeat, setRepeat] = useState("");
  return (
    <Dialog open onOpenChange={(open) => (open ? null : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("shares.users.passwordTitle"), { name: user.spec.name })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("shares.users.passwordDescription"))}
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          <PasswordFields value={pw} repeat={repeat} onValue={setPw} onRepeat={setRepeat} />
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {intl.formatMessage(m("shares.cancel"))}
          </Button>
          <Button
            disabled={!passwordOK(pw, repeat)}
            onClick={() => {
              onClose();
              start(
                intl.formatMessage(m("shares.users.passwordChange"), { name: user.spec.name }),
                undefined,
                {
                  carriesSecrets: true,
                  send: (options) =>
                    updateResource(
                      api,
                      kind,
                      user.id,
                      { spec: user.spec, secrets: { password: pw }, revision: user.revision },
                      options,
                    ),
                },
              );
            }}
          >
            {intl.formatMessage(m("shares.users.passwordButton"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function GroupChoices({
  groups,
  chosen,
  onChange,
}: {
  groups: ShareGroup[];
  chosen: string[];
  onChange: (next: string[]) => void;
}) {
  const intl = useIntl();
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="mb-1 font-medium text-sm">
        {intl.formatMessage(m("shares.users.groups"))}
      </legend>
      {groups.map((g) => (
        <div key={g.id} className="flex items-center gap-2">
          <Checkbox
            id={`group-${g.id}`}
            checked={chosen.includes(g.id)}
            onCheckedChange={(v) =>
              onChange(v === true ? [...chosen, g.id] : chosen.filter((c) => c !== g.id))
            }
          />
          <Label htmlFor={`group-${g.id}`} className="font-normal" translate="no">
            {g.spec.name}
          </Label>
        </div>
      ))}
    </fieldset>
  );
}

function Membership({
  kind,
  user,
  groups,
  onClose,
  start,
}: {
  kind: Kind;
  user: ShareUser;
  groups: ShareGroup[];
  onClose: () => void;
  start: Start;
}) {
  const intl = useIntl();
  const api = useApi();
  const [chosen, setChosen] = useState<string[]>(user.spec.groups ?? []);
  const ownGroups = groups.filter((g) => sameScope(g.scope, user.scope));
  return (
    <Dialog open onOpenChange={(open) => (open ? null : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("shares.users.groupsTitle"), { name: user.spec.name })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("shares.users.groupsDescription"))}
          </DialogDescription>
        </DialogHeader>
        {ownGroups.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("shares.groups.empty"))}
          </p>
        ) : (
          <GroupChoices groups={ownGroups} chosen={chosen} onChange={setChosen} />
        )}
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {intl.formatMessage(m("shares.cancel"))}
          </Button>
          <Button
            onClick={() => {
              onClose();
              start(
                intl.formatMessage(m("shares.users.groupsChange"), { name: user.spec.name }),
                undefined,
                {
                  send: (options) =>
                    updateResource(
                      api,
                      kind,
                      user.id,
                      { spec: { ...user.spec, groups: chosen }, revision: user.revision },
                      options,
                    ),
                },
              );
            }}
          >
            {intl.formatMessage(m("shares.users.groupsButton"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function AddGroup({ kind, onClose, start }: { kind: Kind; onClose: () => void; start: Start }) {
  const intl = useIntl();
  const api = useApi();
  const owners = useOwners();
  const [owner, setOwner] = useState("");
  const account = owner || owners.only;
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const nameError =
    name && !namePattern.test(name)
      ? intl.formatMessage(m("shares.groups.nameInvalid"))
      : undefined;
  return (
    <Dialog open onOpenChange={(open) => (open ? null : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(m("shares.groups.addTitle"))}</DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("shares.groups.addDescription"))}
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          {owners.choose ? (
            <OwnerField
              value={owner}
              accounts={owners.accounts}
              description={intl.formatMessage(m("shares.users.ownerHelp"))}
              onChange={setOwner}
            />
          ) : null}
          <Field label={intl.formatMessage(m("shares.groups.name"))} error={nameError}>
            {(control) => (
              <Input
                {...control}
                value={name}
                spellCheck={false}
                translate="no"
                onChange={(e) => setName(e.target.value.trim().toLowerCase())}
              />
            )}
          </Field>
          <Field label={intl.formatMessage(m("shares.groups.descriptionField"))}>
            {(control) => (
              <Input
                {...control}
                value={description}
                maxLength={200}
                onChange={(e) => setDescription(e.target.value)}
              />
            )}
          </Field>
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {intl.formatMessage(m("shares.cancel"))}
          </Button>
          <Button
            disabled={name === "" || nameError !== undefined}
            onClick={() => {
              const spec = {
                name,
                ...(description.trim() ? { description: description.trim() } : {}),
              };
              onClose();
              start(intl.formatMessage(m("shares.groups.addChange"), { name }), undefined, {
                send: (options) =>
                  createResource(
                    api,
                    kind,
                    { spec, ...(account ? { scope: ownerScope(account) } : {}) },
                    options,
                  ),
              });
            }}
          >
            {intl.formatMessage(m("shares.groups.addButton"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default withScreenMessages(UsersScreen);
