import { useNavigate, useSearch } from "@tanstack/react-router";
import { Forward, Pencil, Plus, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { type AliasSpec, domainOf, kinds, type MailAlias, type MailDomain } from "../api";
import { ListField, lines, TextField } from "../forms";
import { useAliases, useDomains } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import {
  DomainSelect,
  ListSkeleton,
  MailPage,
  NoDomains,
  phaseOf,
  useKind,
  useMailActions,
  useMailFlow,
} from "../parts";

/** A new alias or forwarder at one of the domains, or new settings for one. */
function AliasEditor({
  domains,
  alias,
  domainId,
  onClose,
}: {
  domains: readonly MailDomain[];
  alias?: MailAlias;
  domainId?: string;
  onClose: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const kind = useKind(kinds.alias);
  const at = alias ? domains.find((d) => d.spec.name === domainOf(alias.spec.address)) : undefined;
  const [domain, setDomain] = useState(
    at?.id ?? domainId ?? (domains.length === 1 ? domains[0]?.id : "") ?? "",
  );
  const [local, setLocal] = useState(
    alias ? alias.spec.address.slice(0, alias.spec.address.lastIndexOf("@")) : "",
  );
  const [destinations, setDestinations] = useState<string[]>(alias?.spec.destinations ?? []);
  const [description, setDescription] = useState(alias?.spec.description ?? "");
  const flow = useMailFlow({ onApplied: onClose });
  const p = flow.problems;
  const chosen = domains.find((d) => d.id === domain);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || !chosen) {
      return;
    }
    const spec: AliasSpec = {
      address: `${local.trim().toLowerCase()}@${chosen.spec.name}`,
      destinations: lines(destinations),
      ...(description.trim() ? { description: description.trim() } : {}),
    };
    void flow.preview(
      intl.formatMessage(alias ? t("mail.aliases.reviewUpdate") : t("mail.aliases.reviewCreate"), {
        address: spec.address,
      }),
      {
        send: (options) =>
          alias
            ? updateResource(api, kind, alias.id, { spec, revision: alias.revision }, options)
            : createResource(api, kind, { spec, scope: chosen.scope }, options),
      },
    );
  };
  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>
              {intl.formatMessage(alias ? t("mail.aliases.edit") : t("mail.aliases.new"))}
            </DialogTitle>
            <DialogDescription>
              {intl.formatMessage(t("mail.aliases.editorHelp"))}
            </DialogDescription>
          </DialogHeader>
          <Form onSubmit={submit} className="flex flex-col gap-4">
            {alias ? null : (
              <DomainSelect
                domains={domains}
                value={domain}
                onChange={setDomain}
                label={intl.formatMessage(t("mail.aliases.domain"))}
                check={chosen ? undefined : intl.formatMessage(t("mail.common.chooseDomain"))}
              />
            )}
            <Field
              label={intl.formatMessage(t("mail.aliases.address"))}
              error={p.address}
              className="max-w-md"
            >
              {(control) => (
                <div className="flex items-center gap-2">
                  <Input
                    {...control}
                    value={local}
                    onChange={(e) => setLocal(e.target.value)}
                    spellCheck={false}
                    placeholder={intl.formatMessage(t("mail.placeholder.aliasName"))}
                    required
                  />
                  <span className="shrink-0 text-muted-foreground text-sm">
                    @{chosen?.spec.name ?? ""}
                  </span>
                </div>
              )}
            </Field>
            <ListField
              label={intl.formatMessage(t("mail.aliases.destinations"))}
              description={intl.formatMessage(t("mail.aliases.destinationsHelp"))}
              values={destinations}
              onChange={setDestinations}
              error={p.destinations}
              placeholder={intl.formatMessage(t("mail.placeholder.address"))}
              addLabel={intl.formatMessage(t("mail.form.addAddress"))}
              itemLabel={(n) => intl.formatMessage(t("mail.form.address"), { n })}
            />
            <TextField
              label={intl.formatMessage(t("mail.aliases.description"))}
              value={description}
              onChange={setDescription}
              error={p.description}
            />
            <DialogFooter>
              <Button type="button" variant="outline" onClick={onClose}>
                {intl.formatMessage(t("mail.form.cancel"))}
              </Button>
              <Button type="submit" busy={flow.busy} disabled={!kind}>
                {intl.formatMessage(t("mail.form.review"))}
              </Button>
            </DialogFooter>
          </Form>
        </DialogContent>
      </Dialog>
      {flow.dialog}
    </>
  );
}

/** /mail/aliases: addresses that pass their mail on, to mailboxes here or elsewhere. */
function Aliases({ adding }: { adding?: boolean }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { domain?: unknown };
  const domainId = typeof search.domain === "string" ? search.domain : "";
  const domains = useDomains();
  const aliases = useAliases();
  const actions = useMailActions();
  const [editing, setEditing] = useState<MailAlias | "new" | null>(adding ? "new" : null);
  const domain = (domains.data ?? []).find((d) => d.id === domainId);
  const rows = (aliases.data ?? []).filter(
    (a) => !domain || domainOf(a.spec.address) === domain.spec.name,
  );
  const close = () => {
    setEditing(null);
    if (adding) {
      void navigate({ to: "/mail/aliases", search: domainId ? { domain: domainId } : {} });
    }
  };
  const columns: Column<MailAlias>[] = [
    {
      id: "address",
      header: intl.formatMessage(t("mail.aliases.column.address")),
      value: (a) => a.spec.address,
      sortable: true,
      width: "minmax(14rem, 1.5fr)",
      cell: (a) => (
        <span className="flex min-w-0 flex-col">
          <span className="truncate font-medium">{a.spec.address}</span>
          {a.spec.description ? (
            <span className="truncate text-muted-foreground text-xs">{a.spec.description}</span>
          ) : null}
        </span>
      ),
    },
    {
      id: "destinations",
      header: intl.formatMessage(t("mail.aliases.column.destinations")),
      value: (a) => (a.spec.destinations ?? []).join(", "),
      width: "minmax(16rem, 2fr)",
      cell: (a) => (
        <span className="flex flex-wrap items-center gap-2">
          <span className="break-all text-sm">{(a.spec.destinations ?? []).join(", ")}</span>
          {a.status?.forwarder ? (
            <Badge variant="outline">{intl.formatMessage(t("mail.aliases.forwarder"))}</Badge>
          ) : null}
        </span>
      ),
    },
    {
      id: "phase",
      header: intl.formatMessage(t("mail.common.state")),
      value: (a) => phaseOf(a),
      sortable: true,
      cell: (a) => <PhaseBadge phase={phaseOf(a)} />,
    },
    {
      id: "actions",
      header: intl.formatMessage(t("mail.common.actions")),
      width: "7rem",
      align: "end",
      cell: (a) => (
        <span className="flex justify-end gap-1">
          {allowed(`${kinds.alias}.update`) ? (
            <Button
              aria-haspopup="dialog"
              variant="ghost"
              size="icon-sm"
              aria-label={intl.formatMessage(t("mail.aliases.change"), { address: a.spec.address })}
              onClick={() => setEditing(a)}
            >
              <Pencil aria-hidden="true" />
            </Button>
          ) : null}
          {allowed(`${kinds.alias}.delete`) ? (
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={intl.formatMessage(t("mail.aliases.remove"), { address: a.spec.address })}
              onClick={() => actions.launch(kinds.alias, a as unknown as Resource)}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          ) : null}
        </span>
      ),
    },
  ];
  const list = domains.data ?? [];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.aliases.title"))}
      description={intl.formatMessage(t("mail.aliases.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
      actions={
        allowed(`${kinds.alias}.create`) && list.length > 0 ? (
          <Button aria-haspopup="dialog" onClick={() => setEditing("new")}>
            <Plus aria-hidden="true" />
            {intl.formatMessage(t("mail.aliases.add"))}
          </Button>
        ) : undefined
      }
    >
      {domains.isPending || aliases.isPending ? (
        <ListSkeleton />
      ) : domains.isError || aliases.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.aliases.loadFailed"))}
          error={domains.error ?? aliases.error}
          onRetry={() => {
            void domains.refetch();
            void aliases.refetch();
          }}
        />
      ) : list.length === 0 ? (
        <NoDomains />
      ) : (
        <>
          <DomainSelect
            domains={list}
            value={domainId}
            label={intl.formatMessage(t("mail.aliases.domain"))}
            onChange={(id) => void navigate({ to: "/mail/aliases", search: { domain: id } })}
          />
          {rows.length === 0 ? (
            <EmptyState
              icon={Forward}
              title={intl.formatMessage(t("mail.aliases.empty"))}
              description={intl.formatMessage(t("mail.aliases.emptyHelp"))}
            />
          ) : (
            <DataTable
              id="mail.aliases"
              label={intl.formatMessage(t("mail.aliases.title"))}
              rows={rows}
              rowKey={(a) => a.id}
              columns={columns}
            />
          )}
        </>
      )}
      {editing && list.length > 0 ? (
        <AliasEditor
          key={editing === "new" ? "new" : editing.id}
          domains={list}
          {...(editing === "new" ? {} : { alias: editing })}
          {...(domainId ? { domainId } : {})}
          onClose={close}
        />
      ) : null}
      {actions.dialog}
    </MailPage>
  );
}

export default withMessages(Aliases);

/** /mail/aliases/new: the list with a new alias's form open. */
export const NewAlias = withMessages(() => <Aliases adding />);
