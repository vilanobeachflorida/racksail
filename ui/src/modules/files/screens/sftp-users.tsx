import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FolderKey, Pencil, Plus, Trash2, Unplug } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import {
  createResource,
  deleteResource,
  runAction,
  updateResource,
} from "@/app/screens/resources/api";
import { type Kind, phaseOf, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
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
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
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
import { filesKey, kindNames, type SFTPUserSpec, type SFTPUserStatus, type SSHKey } from "../api";
import { useChange } from "../change";
import { NoAccounts } from "../no-accounts";
import { FilesPage, FilesScreen, ListSkeleton, m, Section, useAccountChoice } from "../parts";

/** An SFTP user as the screen reads it. */
interface SFTPUser {
  resource: Resource;
  spec: SFTPUserSpec;
  status: SFTPUserStatus;
}

/** The SFTP users of an account. */
export function useSFTPUsers(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "sftp-users", account],
    queryFn: async () =>
      (
        (
          await unwrap(
            api.GET("/api/v1/files/sftp-users", {
              params: { query: { scope: `account:${account}`, limit: 1000 } },
            }),
          )
        ).items ?? []
      ).map(
        (r): SFTPUser => ({
          resource: r as unknown as Resource,
          spec: r.spec,
          status: (r.status ?? {}) as SFTPUserStatus,
        }),
      ),
    enabled: account !== "",
  });
}

/** Keys as people paste them: one a line, named by their comment. */
export function keysFromText(text: string, named: readonly SSHKey[] = []): SSHKey[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "")
    .map((line, i) => {
      const known = named.find((k) => k.publicKey === line);
      const comment = line.split(/\s+/).slice(2).join(" ");
      return { name: known?.name ?? (comment || `Key ${i + 1}`), publicKey: line };
    });
}

/** Keys as the form shows them. */
export function keysToText(keys: readonly SSHKey[] | null | undefined): string {
  return (keys ?? []).map((k) => k.publicKey).join("\n");
}

/** Creates or changes an SFTP user, through the change preview. */
function UserForm({
  kind,
  account,
  slug,
  user,
  onClose,
  onApplied,
}: {
  kind: Kind;
  account: string;
  slug: string;
  user: SFTPUser | null;
  onClose: () => void;
  onApplied: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const formId = useId();
  const change = useChange({ onApplied });
  const [name, setName] = useState(user?.spec.name ?? "");
  const [directory, setDirectory] = useState(user?.spec.directory ?? "");
  const [readOnly, setReadOnly] = useState(user?.spec.readOnly ?? false);
  const [password, setPassword] = useState("");
  const [keys, setKeys] = useState(keysToText(user?.spec.sshKeys));
  const [description, setDescription] = useState(user?.spec.description ?? "");
  const [disabled, setDisabled] = useState(user?.spec.disabled ?? false);
  const nameValid = /^[a-z0-9][a-z0-9_-]{0,14}$/.test(name);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!nameValid) {
      return;
    }
    const spec: SFTPUserSpec = {
      name,
      ...(directory.trim() ? { directory: directory.trim().replace(/^\/+|\/+$/g, "") } : {}),
      ...(readOnly ? { readOnly: true } : {}),
      ...(keys.trim() ? { sshKeys: keysFromText(keys, user?.spec.sshKeys ?? []) } : {}),
      ...(description.trim() ? { description: description.trim() } : {}),
      ...(disabled ? { disabled: true } : {}),
      ...(user?.spec.password ? { password: user.spec.password } : {}),
    };
    const secrets = password ? { password } : undefined;
    const title = user
      ? intl.formatMessage(m("files.sftp.changeTitle"), { login: `${slug}-${name}` })
      : intl.formatMessage(m("files.sftp.createTitle"), { login: `${slug}-${name}` });
    change.start(title, undefined, {
      send: (options) =>
        user
          ? updateResource(
              api,
              kind,
              user.resource.id,
              { spec, revision: user.resource.revision, ...(secrets ? { secrets } : {}) },
              options,
            )
          : createResource(
              api,
              kind,
              { spec, scope: { level: "account", id: account }, ...(secrets ? { secrets } : {}) },
              options,
            ),
      carriesSecrets: secrets !== undefined,
    });
  };
  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>
              {intl.formatMessage(user ? m("files.sftp.edit") : m("files.sftp.new"))}
            </DialogTitle>
            <DialogDescription>{intl.formatMessage(m("files.sftp.formHelp"))}</DialogDescription>
          </DialogHeader>
          <Form id={formId} className="flex flex-col gap-4" onSubmit={submit}>
            <Field
              label={intl.formatMessage(m("files.sftp.name"))}
              description={intl.formatMessage(m("files.sftp.nameHelp"), {
                login: `${slug}-${name || "…"}`,
              })}
              {...(name !== "" && !nameValid
                ? {
                    error: intl.formatMessage(m("files.sftp.nameInvalid")),
                    check: intl.formatMessage(m("files.sftp.nameInvalid")),
                  }
                : {})}
            >
              {(control) => (
                <Input
                  {...control}
                  required
                  value={name}
                  disabled={user !== null}
                  autoComplete="off"
                  onChange={(e) => setName(e.target.value.toLowerCase())}
                />
              )}
            </Field>
            <Field
              label={intl.formatMessage(m("files.sftp.folder"))}
              description={intl.formatMessage(m("files.sftp.folderHelp"))}
            >
              {(control) => (
                <Input
                  {...control}
                  value={directory}
                  placeholder="sites/example.com"
                  translate="no"
                  onChange={(e) => setDirectory(e.target.value)}
                />
              )}
            </Field>
            <div className="flex items-center gap-2">
              <Checkbox
                id={`${formId}-read-only`}
                checked={readOnly}
                onCheckedChange={(on) => setReadOnly(on === true)}
              />
              <Label htmlFor={`${formId}-read-only`}>
                {intl.formatMessage(m("files.sftp.readOnly"))}
              </Label>
            </div>
            <Field
              label={intl.formatMessage(m("files.sftp.password"))}
              description={intl.formatMessage(
                user?.spec.password ? m("files.sftp.passwordKeep") : m("files.sftp.passwordHelp"),
              )}
            >
              {(control) => (
                <Input
                  {...control}
                  type="password"
                  autoComplete="new-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              )}
            </Field>
            <Field
              label={intl.formatMessage(m("files.sftp.keys"))}
              description={intl.formatMessage(m("files.sftp.keysHelp"))}
            >
              {(control) => (
                <Textarea
                  {...control}
                  rows={4}
                  className="font-mono text-xs"
                  value={keys}
                  placeholder="ssh-ed25519 AAAA… name@laptop"
                  translate="no"
                  onChange={(e) => setKeys(e.target.value)}
                />
              )}
            </Field>
            <Field label={intl.formatMessage(m("files.sftp.descriptionLabel"))}>
              {(control) => (
                <Input
                  {...control}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                />
              )}
            </Field>
            {user ? (
              <div className="flex items-center gap-2">
                <Checkbox
                  id={`${formId}-disabled`}
                  checked={disabled}
                  onCheckedChange={(on) => setDisabled(on === true)}
                />
                <Label htmlFor={`${formId}-disabled`}>
                  {intl.formatMessage(m("files.sftp.disabled"))}
                </Label>
              </div>
            ) : null}
          </Form>
          <DialogFooter>
            <Button variant="ghost" onClick={onClose}>
              {intl.formatMessage(m("files.ask.cancel"))}
            </Button>
            <Button type="submit" form={formId}>
              {intl.formatMessage(m("files.sftp.review"))}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {change.dialog}
    </>
  );
}

/** /files/sftp-users: an account's SFTP users. */
function SFTPUsers() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const client = useQueryClient();
  const choice = useAccountChoice();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === kindNames.sftpUser);
  const account = choice.account?.id ?? "";
  const slug = choice.account?.spec.slug ?? "";
  const users = useSFTPUsers(account);
  const change = useChange({
    onApplied: () =>
      void client.invalidateQueries({ queryKey: [...filesKey, "sftp-users", account] }),
  });
  const [editing, setEditing] = useState<SFTPUser | "new" | null>(null);
  usePageTitle(intl.formatMessage(m("files.sftp.title")));
  const host = window.location.hostname;
  return (
    <FilesPage
      title={intl.formatMessage(m("files.sftp.title"))}
      description={intl.formatMessage(m("files.sftp.description"))}
      actions={
        <>
          {choice.account ? (
            <AccountSelect
              accounts={choice.accounts}
              value={choice.account.id}
              onChange={choice.choose}
            />
          ) : null}
          {kind && account && allowed("files.sftp_user.create") ? (
            <Button aria-haspopup="dialog" onClick={() => setEditing("new")}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("files.sftp.new"))}
            </Button>
          ) : null}
        </>
      }
    >
      {/* Without an account, there are no users to wait for. */}
      {choice.isPending || (choice.account && users.isPending) ? (
        <ListSkeleton />
      ) : choice.isError || users.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.sftp.loadFailed"))}
          error={choice.error ?? users.error}
          onRetry={() => void users.refetch()}
        />
      ) : !choice.account ? (
        <NoAccounts icon={FolderKey} />
      ) : (users.data ?? []).length === 0 ? (
        <EmptyState
          icon={FolderKey}
          title={intl.formatMessage(m("files.sftp.none"))}
          description={intl.formatMessage(m("files.sftp.noneHelp"))}
        />
      ) : (
        <Section
          title={intl.formatMessage(m("files.sftp.listTitle"), { count: users.data?.length ?? 0 })}
          description={intl.formatMessage(m("files.sftp.connectHelp"), { host })}
        >
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("files.sftp.signsInAs"))}</TableHead>
                <TableHead>{intl.formatMessage(m("files.sftp.folder"))}</TableHead>
                <TableHead>{intl.formatMessage(m("files.sftp.signIn"))}</TableHead>
                <TableHead>{intl.formatMessage(m("files.sftp.state"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("files.browser.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(users.data ?? []).map((u) => {
                const phase = phaseOf(u.resource);
                return (
                  <TableRow key={u.resource.id}>
                    <TableCell>
                      <span className="font-mono text-sm">
                        {u.status.login ?? `${slug}-${u.spec.name}`}
                      </span>
                      {u.spec.description ? (
                        <span className="block text-muted-foreground text-xs">
                          {u.spec.description}
                        </span>
                      ) : null}
                    </TableCell>
                    <TableCell className="break-all">
                      {u.spec.directory || intl.formatMessage(m("files.sftp.wholeAccount"))}
                      {u.spec.readOnly ? (
                        <Badge variant="outline" className="ms-2">
                          {intl.formatMessage(m("files.sftp.readOnlyBadge"))}
                        </Badge>
                      ) : null}
                    </TableCell>
                    <TableCell>
                      {intl.formatMessage(m("files.sftp.signInValue"), {
                        how: u.status.signIn ?? "none",
                      })}
                    </TableCell>
                    <TableCell>
                      <StatusDot
                        status={
                          phase === "ready"
                            ? "ok"
                            : phase === "failed"
                              ? "error"
                              : phase === "degraded"
                                ? "warning"
                                : "pending"
                        }
                        label={intl.formatMessage(m("files.sftp.phase"), { phase })}
                      />
                    </TableCell>
                    <TableCell className="text-end">
                      <div className="flex justify-end gap-1">
                        {allowed("files.sftp_user.update") ? (
                          <Button
                            aria-haspopup="dialog"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={intl.formatMessage(m("files.sftp.editOne"), {
                              name: u.spec.name,
                            })}
                            onClick={() => setEditing(u)}
                          >
                            <Pencil aria-hidden="true" />
                          </Button>
                        ) : null}
                        {kind && allowed("files.sftp_user.disconnect") ? (
                          <Button
                            aria-haspopup="dialog"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={intl.formatMessage(m("files.sftp.disconnect"), {
                              name: u.spec.name,
                            })}
                            onClick={() =>
                              change.start(
                                intl.formatMessage(m("files.sftp.disconnect"), {
                                  name: u.spec.name,
                                }),
                                undefined,
                                {
                                  send: (options) =>
                                    runAction(
                                      api,
                                      kind,
                                      u.resource.id,
                                      "disconnect",
                                      undefined,
                                      options,
                                    ),
                                },
                              )
                            }
                          >
                            <Unplug aria-hidden="true" />
                          </Button>
                        ) : null}
                        {kind && allowed("files.sftp_user.delete") ? (
                          <Button
                            aria-haspopup="dialog"
                            size="icon-sm"
                            variant="ghost"
                            aria-label={intl.formatMessage(m("files.sftp.delete"), {
                              name: u.spec.name,
                            })}
                            onClick={() =>
                              change.start(
                                intl.formatMessage(m("files.sftp.delete"), { name: u.spec.name }),
                                intl.formatMessage(m("files.sftp.deleteHelp")),
                                {
                                  send: (options) =>
                                    deleteResource(
                                      api,
                                      kind,
                                      u.resource.id,
                                      u.resource.revision,
                                      options,
                                    ),
                                },
                              )
                            }
                          >
                            <Trash2 aria-hidden="true" />
                          </Button>
                        ) : null}
                      </div>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </Section>
      )}
      {editing && kind && choice.account ? (
        <UserForm
          kind={kind}
          account={account}
          slug={slug}
          user={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
          onApplied={() => {
            setEditing(null);
            void client.invalidateQueries({ queryKey: [...filesKey, "sftp-users", account] });
          }}
        />
      ) : null}
      {change.dialog}
    </FilesPage>
  );
}

export default function SFTPUsersScreen() {
  return (
    <FilesScreen>
      <SFTPUsers />
    </FilesScreen>
  );
}
