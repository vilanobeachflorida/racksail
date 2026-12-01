import { useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, SquareTerminal, Unplug } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import {
  createResource,
  deleteResource,
  runAction,
  updateResource,
} from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Textarea } from "@/design/components/ui/input";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { AccountSelect } from "../account-select";
import { filesKey, kindNames, type ShellSpec, type ShellStatus, useKeys } from "../api";
import { useChange } from "../change";
import { FilesPage, FilesScreen, ListSkeleton, m, Section, useAccountChoice } from "../parts";
import { keysFromText, keysToText } from "./sftp-users";
import { useShellOf } from "./terminal";

/** The people of an account, who may sign in with their own keys. */
function usePeople(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "people", account],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/core/users", {
            params: { query: { scope: `account:${account}`, limit: 1000 } },
          }),
        )
      ).items ?? [],
    enabled: account !== "",
  });
}

/** Shell access: on or off, SSH sign-ins, who signs in and with which keys. */
function ShellAccess({ kind, account, slug }: { kind: Kind; account: string; slug: string }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const client = useQueryClient();
  const { session } = useSession();
  const shell = useShellOf(account);
  const people = usePeople(account);
  const formId = useId();
  const refresh = () => {
    void client.invalidateQueries({ queryKey: [...filesKey, "shell", account] });
    void client.invalidateQueries({ queryKey: [...filesKey, "keys", account] });
  };
  const change = useChange({ onApplied: refresh });
  const current = shell.data as unknown as
    | (Resource & { spec: ShellSpec; status?: ShellStatus })
    | null
    | undefined;
  const [ssh, setSSH] = useState<boolean | null>(null);
  const [chosen, setChosen] = useState<ReadonlySet<string> | null>(null);
  const [keys, setKeys] = useState<string | null>(null);
  if (shell.isPending) {
    return <ListSkeleton rows={3} />;
  }
  if (shell.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.keys.shellLoadFailed"))}
        error={shell.error}
        onRetry={() => void shell.refetch()}
      />
    );
  }
  if (!current) {
    return (
      <Section
        title={intl.formatMessage(m("files.keys.shellTitle"))}
        description={intl.formatMessage(m("files.keys.shellOff"), { slug })}
      >
        {allowed("files.shell.create") ? (
          <Button
            aria-haspopup="dialog"
            className="self-start"
            onClick={() =>
              change.start(
                intl.formatMessage(m("files.keys.turnOn"), { slug }),
                intl.formatMessage(m("files.keys.turnOnHelp")),
                {
                  send: (options) =>
                    createResource(
                      api,
                      kind,
                      { spec: {}, scope: { level: "account", id: account } },
                      options,
                    ),
                },
              )
            }
          >
            <SquareTerminal aria-hidden="true" />
            {intl.formatMessage(m("files.keys.turnOn"), { slug })}
          </Button>
        ) : null}
        {change.dialog}
      </Section>
    );
  }
  const spec = current.spec;
  const sshOn = ssh ?? spec.ssh ?? false;
  const listed = chosen ?? new Set(spec.people ?? []);
  const typed = keys ?? keysToText(spec.keys);
  const me = session?.user.id;
  const candidates = [
    ...(people.data ?? []).map((p) => ({ id: p.id, name: p.spec.name || p.spec.username })),
  ];
  if (me && !candidates.some((c) => c.id === me)) {
    candidates.unshift({ id: me, name: session?.user.name ?? me });
  }
  for (const id of spec.people ?? []) {
    if (!candidates.some((c) => c.id === id)) {
      candidates.push({ id, name: id });
    }
  }
  const editable = allowed("files.shell.update");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next: ShellSpec = {
      ...(sshOn ? { ssh: true } : {}),
      ...(listed.size > 0 ? { people: [...listed] } : {}),
      ...(typed.trim() ? { keys: keysFromText(typed, spec.keys ?? []) } : {}),
    };
    change.start(intl.formatMessage(m("files.keys.changeTitle"), { slug }), undefined, {
      send: (options) =>
        updateResource(api, kind, current.id, { spec: next, revision: current.revision }, options),
    });
  };
  const leftOut = new Set(current.status?.leftOut ?? []);
  return (
    <Section
      title={intl.formatMessage(m("files.keys.shellTitle"))}
      description={intl.formatMessage(
        sshOn ? m("files.keys.shellOnSSH") : m("files.keys.shellOn"),
        { login: current.status?.login ?? `${slug}-shell`, host: window.location.hostname },
      )}
      actions={
        <>
          {allowed("files.shell.disconnect") && spec.ssh ? (
            <Button
              aria-haspopup="dialog"
              variant="ghost"
              onClick={() =>
                change.start(intl.formatMessage(m("files.keys.disconnect"), { slug }), undefined, {
                  send: (options) =>
                    runAction(api, kind, current.id, "disconnect", undefined, options),
                })
              }
            >
              <Unplug aria-hidden="true" />
              {intl.formatMessage(m("files.keys.disconnect"), { slug })}
            </Button>
          ) : null}
          {allowed("files.shell.delete") ? (
            <Button
              aria-haspopup="dialog"
              variant="ghost"
              onClick={() =>
                change.start(
                  intl.formatMessage(m("files.keys.turnOff"), { slug }),
                  intl.formatMessage(m("files.keys.turnOffHelp")),
                  {
                    send: (options) =>
                      deleteResource(api, kind, current.id, current.revision, options),
                  },
                )
              }
            >
              {intl.formatMessage(m("files.keys.turnOff"), { slug })}
            </Button>
          ) : null}
        </>
      }
    >
      <form id={formId} className="flex flex-col gap-4" onSubmit={submit}>
        <div className="flex items-center gap-3">
          <Switch
            id={`${formId}-ssh`}
            checked={sshOn}
            disabled={!editable}
            onCheckedChange={(on) => setSSH(on)}
          />
          <Label htmlFor={`${formId}-ssh`}>{intl.formatMessage(m("files.keys.ssh"))}</Label>
        </div>
        {sshOn ? (
          <>
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-1 font-medium text-sm">
                {intl.formatMessage(m("files.keys.people"))}
              </legend>
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m("files.keys.peopleHelp"))}
              </p>
              {candidates.map((p) => (
                <div key={p.id} className="flex items-center gap-2">
                  <Checkbox
                    id={`${formId}-person-${p.id}`}
                    checked={listed.has(p.id)}
                    disabled={!editable}
                    onCheckedChange={(on) => {
                      const next = new Set(listed);
                      if (on === true) {
                        next.add(p.id);
                      } else {
                        next.delete(p.id);
                      }
                      setChosen(next);
                    }}
                  />
                  <Label htmlFor={`${formId}-person-${p.id}`}>
                    {p.id === me
                      ? intl.formatMessage(m("files.keys.you"), { name: p.name })
                      : p.name}
                  </Label>
                  {leftOut.has(p.id) ? (
                    <Badge variant="warning">{intl.formatMessage(m("files.keys.leftOut"))}</Badge>
                  ) : null}
                </div>
              ))}
            </fieldset>
            <Field
              label={intl.formatMessage(m("files.keys.further"))}
              description={intl.formatMessage(m("files.keys.furtherHelp"))}
            >
              {(control) => (
                <Textarea
                  {...control}
                  rows={3}
                  className="font-mono text-xs"
                  value={typed}
                  disabled={!editable}
                  onChange={(e) => setKeys(e.target.value)}
                />
              )}
            </Field>
          </>
        ) : null}
        {editable ? (
          <Button type="submit" className="self-start">
            {intl.formatMessage(m("files.keys.review"))}
          </Button>
        ) : null}
      </form>
      {change.dialog}
    </Section>
  );
}

/** Every key that signs in to an account, with whose it is. */
export function KeysList({ account }: { account: string }) {
  const intl = useIntl();
  const keys = useKeys(account);
  if (keys.isPending) {
    return <ListSkeleton rows={3} />;
  }
  if (keys.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.keys.loadFailed"))}
        error={keys.error}
        onRetry={() => void keys.refetch()}
      />
    );
  }
  const list = keys.data ?? [];
  return (
    <Section
      title={intl.formatMessage(m("files.keys.listTitle"))}
      description={intl.formatMessage(m("files.keys.listHelp"))}
    >
      {list.length === 0 ? (
        <EmptyState
          icon={KeyRound}
          title={intl.formatMessage(m("files.keys.none"))}
          description={intl.formatMessage(m("files.keys.noneHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("files.keys.key"))}</TableHead>
              <TableHead>{intl.formatMessage(m("files.keys.whose"))}</TableHead>
              <TableHead>{intl.formatMessage(m("files.keys.signsInAs"))}</TableHead>
              <TableHead>{intl.formatMessage(m("files.keys.state"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.map((k) => (
              <TableRow key={`${k.owner}/${k.fingerprint}`}>
                <TableCell>
                  <span className="block">{k.name}</span>
                  <span className="block break-all font-mono text-muted-foreground text-xs">
                    {k.type} {k.fingerprint}
                  </span>
                </TableCell>
                <TableCell>
                  {intl.formatMessage(m("files.keys.source"), {
                    source: k.source,
                    name: k.ownerName,
                  })}
                </TableCell>
                <TableCell className="font-mono text-sm">{k.login}</TableCell>
                <TableCell>
                  <Badge variant={k.active ? "success" : "neutral"}>
                    {intl.formatMessage(
                      k.active ? m("files.keys.active") : m("files.keys.inactive"),
                    )}
                  </Badge>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </Section>
  );
}

/** /files/ssh-keys: an account's shell access and every SSH key that signs in to it. */
function SSHKeys() {
  const intl = useIntl();
  const choice = useAccountChoice();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === kindNames.shell);
  usePageTitle(intl.formatMessage(m("files.keys.title")));
  return (
    <FilesPage
      title={intl.formatMessage(m("files.keys.title"))}
      description={intl.formatMessage(m("files.keys.description"))}
      actions={
        choice.account ? (
          <AccountSelect
            accounts={choice.accounts}
            value={choice.account.id}
            onChange={choice.choose}
          />
        ) : undefined
      }
    >
      {choice.isPending || kinds.isPending ? (
        <ListSkeleton />
      ) : choice.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.account.loadFailed"))}
          error={choice.error}
          onRetry={choice.refetch}
        />
      ) : !choice.account ? (
        <EmptyState
          icon={KeyRound}
          title={intl.formatMessage(m("files.account.none"))}
          description={intl.formatMessage(m("files.account.noneHelp"))}
        />
      ) : (
        <>
          {kind ? (
            <ShellAccess
              key={choice.account.id}
              kind={kind}
              account={choice.account.id}
              slug={choice.account.spec.slug}
            />
          ) : null}
          <KeysList account={choice.account.id} />
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("files.keys.ownKeys"))}
          </p>
        </>
      )}
    </FilesPage>
  );
}

export default function SSHKeysScreen() {
  return (
    <FilesScreen>
      <SSHKeys />
    </FilesScreen>
  );
}
