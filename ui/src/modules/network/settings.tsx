import { Pencil, Plus, RefreshCw, RotateCcw } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import {
  kinds,
  type ProviderSpec,
  type ProviderStatus,
  type SettingsSpec,
  type SettingsStatus,
} from "./api";
import { useNetworkChanges } from "./changes";
import { useNetworkUpdates } from "./hooks";
import { withNetworkMessages } from "./i18n";
import { LoadFailed } from "./layout";
import { Mono, ResourcePhase, RowActions, Section, Values } from "./parts";
import { PendingChange } from "./pending";
import { useTypedList } from "./resources";
import { m } from "./text";

/** The failover providers whose addresses can be moved to this server. */
function Providers() {
  const intl = useIntl();
  const allowed = usePermission();
  const changes = useNetworkChanges();
  const providers = useTypedList<ProviderSpec, ProviderStatus>(kinds.provider);
  const kind = providers.kind;
  return (
    <Section
      id="network-providers"
      title={intl.formatMessage(m("network.providers.title"))}
      description={intl.formatMessage(m("network.providers.description"))}
      actions={
        kind && allowed("network.failover_provider.create") ? (
          <Button
            aria-haspopup="dialog"
            variant="outline"
            size="sm"
            onClick={() =>
              changes.start({ type: "edit", kind, initial: { provider: "hetzner-cloud" } })
            }
          >
            <Plus aria-hidden="true" />
            {intl.formatMessage(m("network.providers.add"))}
          </Button>
        ) : null
      }
    >
      {providers.error ? (
        <LoadFailed error={providers.error} onRetry={() => void providers.refetch()} />
      ) : !providers.items ? (
        <Skeleton className="h-16 w-full" />
      ) : providers.items.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("network.providers.none"))}
          description={intl.formatMessage(m("network.providers.none_description"))}
        />
      ) : (
        <Table aria-labelledby="network-providers">
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("network.providers.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("network.providers.addresses"))}</TableHead>
              <TableHead>{intl.formatMessage(m("network.state"))}</TableHead>
              <TableHead>
                <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {providers.items.map((p) => (
              <TableRow key={p.id}>
                <TableCell>
                  <div className="flex flex-col gap-0.5">
                    <span className="font-medium">{p.spec.name}</span>
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("network.providers.at"), {
                        // A select names its choices without hyphens.
                        name: p.spec.provider.replaceAll("-", "_"),
                        provider: p.spec.provider,
                        server: p.spec.server,
                      })}
                    </span>
                  </div>
                </TableCell>
                <TableCell>
                  <ul className="flex flex-col gap-1">
                    {(p.status?.addresses ?? []).map((a) => (
                      <li key={a.address} className="flex flex-wrap items-center gap-2">
                        <Mono>{a.address}</Mono>
                        <span className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("network.providers.routed"), {
                            here: a.here ? "yes" : "no",
                          })}
                        </span>
                      </li>
                    ))}
                  </ul>
                  {p.status?.checkedAt ? (
                    <span className="text-muted-foreground text-xs">
                      <When time={p.status.checkedAt} />
                    </span>
                  ) : null}
                </TableCell>
                <TableCell>
                  <ResourcePhase resource={p} />
                </TableCell>
                <TableCell>
                  <div className="flex items-center justify-end gap-1">
                    {kind && allowed("network.failover_provider.read") ? (
                      <Button
                        aria-haspopup="dialog"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={intl.formatMessage(m("network.providers.refresh_named"), {
                          name: p.spec.name,
                        })}
                        onClick={() =>
                          changes.start({ type: "action", kind, resource: p, action: "refresh" })
                        }
                      >
                        <RefreshCw aria-hidden="true" />
                      </Button>
                    ) : null}
                    <RowActions
                      name={p.spec.name}
                      canEdit={allowed("network.failover_provider.update")}
                      canDelete={allowed("network.failover_provider.delete")}
                      onEdit={() => kind && changes.start({ type: "edit", kind, resource: p })}
                      onDelete={() => kind && changes.start({ type: "delete", kind, resource: p })}
                    />
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {changes.dialog}
    </Section>
  );
}

/** /settings/network/general: the server's name, the blocklists checked and failover providers. */
function NetworkSettings() {
  const intl = useIntl();
  const allowed = usePermission();
  const f = useFormat();
  const changes = useNetworkChanges();
  useNetworkUpdates();
  const settings = useTypedList<SettingsSpec, SettingsStatus>(kinds.settings);
  const own = settings.items?.[0];
  const kind = settings.kind;
  return (
    <div className="flex flex-col gap-6">
      <PendingChange />
      <Section
        id="network-settings"
        title={intl.formatMessage(m("network.settings.title"))}
        description={intl.formatMessage(m("network.settings.description"))}
        actions={
          kind && own && allowed("network.settings.update") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              size="sm"
              onClick={() => changes.start({ type: "edit", kind, resource: own })}
            >
              <Pencil aria-hidden="true" />
              {intl.formatMessage(m("network.change"))}
            </Button>
          ) : null
        }
      >
        {settings.error ? (
          <LoadFailed error={settings.error} onRetry={() => void settings.refetch()} />
        ) : !settings.items ? (
          <Skeleton className="h-24 w-full" />
        ) : !own ? (
          // The module makes them when it first starts, once the server's
          // agent answers, and the list follows when it does.
          <EmptyState title={intl.formatMessage(m("network.settings.missing"))} />
        ) : (
          <div className="flex flex-col gap-4">
            {own.status?.rolledBack && kind ? (
              <Alert
                tone="danger"
                title={intl.formatMessage(m("network.settings.rolled_back"))}
                actions={
                  allowed("network.settings.update") ? (
                    <Button
                      aria-haspopup="dialog"
                      size="sm"
                      variant="outline"
                      onClick={() =>
                        changes.start({
                          type: "action",
                          kind,
                          resource: own,
                          action: "apply_again",
                        })
                      }
                    >
                      <RotateCcw aria-hidden="true" />
                      {intl.formatMessage(m("network.settings.apply_again"))}
                    </Button>
                  ) : null
                }
              >
                {intl.formatMessage(m("network.settings.rolled_back_description"), {
                  when: own.status.rolledBackAt
                    ? f.relative(new Date(own.status.rolledBackAt))
                    : "",
                })}
              </Alert>
            ) : null}
            <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[max-content_1fr]">
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.name_section.hostname"))}
              </dt>
              <dd>
                <Mono className="text-sm">{own.spec.hostname}</Mono>
              </dd>
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.name_section.fqdn"))}
              </dt>
              <dd>
                {own.status?.fqdn ? (
                  <Mono className="text-sm">{own.status.fqdn}</Mono>
                ) : (
                  <span className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("network.name_section.no_fqdn"))}
                  </span>
                )}
              </dd>
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.settings.blocklists"))}
              </dt>
              <dd>
                <Values values={own.spec.blocklists} />
              </dd>
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.settings.mail_probe"))}
              </dt>
              <dd>
                <Mono className="text-sm">{own.spec.mailProbe ?? ""}</Mono>
              </dd>
            </dl>
          </div>
        )}
      </Section>
      <Providers />
      {changes.dialog}
    </div>
  );
}

export default withNetworkMessages(NetworkSettings);
