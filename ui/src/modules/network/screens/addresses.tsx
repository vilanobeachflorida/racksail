import { useQueryClient } from "@tanstack/react-query";
import { MoveRight, Plus, SearchCheck } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useKinds } from "@/app/screens/resources/kinds";
import { resourcesKey } from "@/app/screens/resources/queries";
import { ResourceLink, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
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
import {
  type AddressSpec,
  type AddressStatus,
  checkAddress,
  checkMail,
  kinds,
  type SettingsSpec,
  type SettingsStatus,
  type Typed,
} from "../api";
import { useNetworkChanges } from "../changes";
import { networkKey } from "../hooks";
import { withNetworkMessages } from "../i18n";
import { LoadFailed, NetworkScreen } from "../layout";
import { Mono, RoleBadge, RowActions, Section, Values } from "../parts";
import { useTypedList } from "../resources";
import { m } from "../text";

type Address = Typed<AddressSpec, AddressStatus>;

/** Whether an address is on a blocklist, as its last check found. */
function Blocklists({ address }: { address: Address }) {
  const intl = useIntl();
  const status = address.status;
  if (!status?.checkedAt) {
    return (
      <span className="text-muted-foreground text-sm">
        {intl.formatMessage(m("network.addresses.not_checked"))}
      </span>
    );
  }
  const listed = (status.blocklists ?? []).filter((b) => b.listed).map((b) => b.zone);
  return (
    <div className="flex flex-col gap-1">
      {listed.length > 0 ? (
        <StatusDot
          status="error"
          label={intl.formatMessage(m("network.addresses.listed"), {
            blocklists: intl.formatList(listed),
          })}
        />
      ) : (
        <StatusDot status="ok" label={intl.formatMessage(m("network.addresses.clean"))} />
      )}
      <span className="text-muted-foreground text-xs">
        <When time={status.checkedAt} />
      </span>
    </div>
  );
}

/** The reverse DNS names an address has, and whether they are the one it should have. */
function ReverseNames({ address }: { address: Address }) {
  const intl = useIntl();
  const names = address.status?.reverseNames ?? [];
  const want = address.spec.reverseName;
  const matches = !want || names.some((n) => n.replace(/\.$/, "") === want.replace(/\.$/, ""));
  return (
    <div className="flex flex-col gap-1">
      <Values values={names} />
      {address.status?.checkedAt && !matches ? (
        <Badge variant="warning">
          {intl.formatMessage(m("network.addresses.reverse_mismatch"), { name: want })}
        </Badge>
      ) : null}
    </div>
  );
}

/** Whether mail can leave the server on port 25, as the last check found. */
function OutgoingMail() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const settings = useTypedList<SettingsSpec, SettingsStatus>(kinds.settings);
  const [busy, setBusy] = useState(false);
  const mail = settings.items?.[0]?.status?.mail;
  const check = async () => {
    setBusy(true);
    try {
      const result = await checkMail(api);
      if (result.open) {
        toast.success(intl.formatMessage(m("network.mail.open_now"), { target: result.target }));
      } else {
        toast.warning(intl.formatMessage(m("network.mail.blocked_now"), { target: result.target }));
      }
      await queryClient.invalidateQueries({ queryKey: resourcesKey(kinds.settings) });
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Section
      id="network-mail"
      title={intl.formatMessage(m("network.mail.title"))}
      description={intl.formatMessage(m("network.mail.description"))}
      actions={
        allowed("network.settings.read") ? (
          <Button variant="outline" size="sm" busy={busy} onClick={() => void check()}>
            <SearchCheck aria-hidden="true" />
            {intl.formatMessage(m("network.check_now"))}
          </Button>
        ) : null
      }
    >
      {settings.loading ? (
        <Skeleton className="h-10 w-full" />
      ) : mail ? (
        <div className="flex flex-col gap-1">
          <StatusDot
            status={mail.open ? "ok" : "warning"}
            label={intl.formatMessage(m(mail.open ? "network.mail.open" : "network.mail.blocked"), {
              target: mail.target,
            })}
          />
          {mail.result ? (
            <p className="text-muted-foreground text-sm">
              <Mono>{mail.result}</Mono>
            </p>
          ) : null}
          <span className="text-muted-foreground text-xs">
            <When time={mail.at} />
          </span>
        </div>
      ) : (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("network.mail.not_checked"))}
        </p>
      )}
    </Section>
  );
}

/** /addresses: the server's IP addresses, their roles, NAT, reverse DNS and blocklist checks. */
function AddressesScreen() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const changes = useNetworkChanges();
  const allKinds = useKinds().data ?? [];
  const addresses = useTypedList<AddressSpec, AddressStatus>(kinds.address);
  const kind = addresses.kind;
  const [checking, setChecking] = useState<string | null>(null);
  const check = async (address: Address) => {
    setChecking(address.id);
    try {
      const result = await checkAddress(api, address.id);
      const listed = (result.blocklists ?? []).filter((b) => b.listed).map((b) => b.zone);
      if (result.skipped) {
        toast.info(intl.formatMessage(m("network.addresses.skipped"), { address: result.address }));
      } else if (listed.length > 0) {
        toast.warning(
          intl.formatMessage(m("network.addresses.listed_now"), {
            address: result.address,
            blocklists: intl.formatList(listed),
          }),
        );
      } else {
        toast.success(
          intl.formatMessage(m("network.addresses.clean_now"), { address: result.address }),
        );
      }
      await queryClient.invalidateQueries({ queryKey: resourcesKey(kinds.address) });
      await queryClient.invalidateQueries({ queryKey: networkKey });
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setChecking(null);
    }
  };
  return (
    <NetworkScreen
      title={m("network.addresses.title")}
      description={m("network.addresses.description")}
      kind={kinds.address}
      actions={
        kind && allowed("network.address.create") ? (
          <Button
            aria-haspopup="dialog"
            onClick={() => changes.start({ type: "edit", kind, initial: { role: "shared" } })}
          >
            <Plus aria-hidden="true" />
            {intl.formatMessage(m("network.addresses.add"))}
          </Button>
        ) : null
      }
    >
      <Section
        id="network-addresses"
        title={intl.formatMessage(m("network.addresses.list"))}
        description={intl.formatMessage(m("network.addresses.list_description"))}
      >
        {addresses.error ? (
          <LoadFailed error={addresses.error} onRetry={() => void addresses.refetch()} />
        ) : !addresses.items ? (
          <Skeleton className="h-32 w-full" />
        ) : addresses.items.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("network.addresses.none"))}
            description={intl.formatMessage(m("network.addresses.none_description"))}
          />
        ) : (
          <Table aria-labelledby="network-addresses">
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("network.addresses.address"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.addresses.role"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.addresses.public"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.addresses.reverse"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.addresses.blocklists"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {addresses.items.map((a) => (
                <TableRow key={a.id}>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <Mono className="font-medium text-sm">{`${a.spec.address}/${a.spec.prefix}`}</Mono>
                      <span className="text-muted-foreground text-xs">
                        {a.spec.external
                          ? intl.formatMessage(m("network.addresses.external"), {
                              interface: a.spec.interface,
                            })
                          : intl.formatMessage(m("network.addresses.on"), {
                              interface: a.spec.interface,
                            })}
                      </span>
                      {a.status && !a.status.present ? (
                        <Badge variant="warning">
                          {intl.formatMessage(m("network.addresses.missing"))}
                        </Badge>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col items-start gap-1">
                      <div className="flex flex-wrap gap-1">
                        <RoleBadge role={a.spec.role} />
                        {a.spec.outbound ? (
                          <Badge variant="info">
                            {intl.formatMessage(m("network.addresses.outbound"))}
                          </Badge>
                        ) : null}
                      </div>
                      {a.spec.owner ? <ResourceLink id={a.spec.owner} kinds={allKinds} /> : null}
                      {a.spec.nameserver ? <Mono>{a.spec.nameserver}</Mono> : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    {a.spec.public ? (
                      <Mono>{a.spec.public}</Mono>
                    ) : (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("network.addresses.direct"))}
                      </span>
                    )}
                  </TableCell>
                  <TableCell>
                    <ReverseNames address={a} />
                  </TableCell>
                  <TableCell>
                    <Blocklists address={a} />
                  </TableCell>
                  <TableCell>
                    <div className="flex items-center justify-end gap-1">
                      <Button
                        variant="ghost"
                        size="sm"
                        busy={checking === a.id}
                        aria-label={intl.formatMessage(m("network.addresses.check_named"), {
                          address: a.spec.address,
                        })}
                        onClick={() => void check(a)}
                      >
                        <SearchCheck aria-hidden="true" />
                        {intl.formatMessage(m("network.check_now"))}
                      </Button>
                      {kind &&
                      a.spec.failover &&
                      !a.status?.routedHere &&
                      allowed("network.address.update") ? (
                        <Button
                          aria-haspopup="dialog"
                          variant="outline"
                          size="sm"
                          onClick={() =>
                            changes.start({
                              type: "action",
                              kind,
                              resource: a,
                              action: "take_over",
                            })
                          }
                        >
                          <MoveRight aria-hidden="true" />
                          {intl.formatMessage(m("network.addresses.take_over"))}
                        </Button>
                      ) : null}
                      <RowActions
                        name={a.spec.address}
                        canEdit={allowed("network.address.update")}
                        canDelete={allowed("network.address.delete")}
                        onEdit={() => kind && changes.start({ type: "edit", kind, resource: a })}
                        onDelete={() =>
                          kind && changes.start({ type: "delete", kind, resource: a })
                        }
                      />
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      <OutgoingMail />
      {changes.dialog}
    </NetworkScreen>
  );
}

export default withNetworkMessages(AddressesScreen);
