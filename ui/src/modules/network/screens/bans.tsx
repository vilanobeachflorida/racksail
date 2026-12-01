import { useInfiniteQuery } from "@tanstack/react-query";
import { Ban as BanIcon, Pencil, ShieldOff } from "lucide-react";
import { useMemo } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Duration, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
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
import { useApi } from "@/lib/api/context";
import { type BanList, type FirewallSpec, type FirewallStatus, kinds, listBans } from "../api";
import { useNetworkChanges } from "../changes";
import { networkKey } from "../hooks";
import { withNetworkMessages } from "../i18n";
import { LoadFailed, NetworkScreen } from "../layout";
import { Mono, Section, Values } from "../parts";
import { useTypedList } from "../resources";
import { m } from "../text";

/** The bans in force, a page at a time, since a wave of attempts can ban thousands. */
function useBans() {
  const api = useApi();
  return useInfiniteQuery({
    queryKey: [...networkKey, "bans"],
    queryFn: ({ pageParam }) => listBans(api, pageParam || undefined),
    initialPageParam: "",
    getNextPageParam: (last: BanList) => last.next || undefined,
  });
}

/** /bans: who the brute-force watchers and people banned, and how the watchers ban. */
function BansScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const changes = useNetworkChanges();
  const bans = useBans();
  const list = useMemo(() => (bans.data?.pages ?? []).flatMap((p) => p.bans ?? []), [bans.data]);
  const firewall = useTypedList<FirewallSpec, FirewallStatus>(kinds.firewall);
  const fw = firewall.items?.[0];
  const kind = firewall.kind;
  const canBan = Boolean(kind && fw && allowed("network.firewall.update"));
  const jails = fw?.status?.jails ?? [];
  return (
    <NetworkScreen
      title={m("network.bans.title")}
      description={m("network.bans.description")}
      kind={kinds.firewall}
      actions={
        canBan && kind && fw ? (
          <Button
            aria-haspopup="dialog"
            onClick={() => changes.start({ type: "action", kind, resource: fw, action: "ban" })}
          >
            <BanIcon aria-hidden="true" />
            {intl.formatMessage(m("network.bans.ban"))}
          </Button>
        ) : null
      }
    >
      <Section
        id="network-bans"
        title={intl.formatMessage(m("network.bans.now"))}
        description={intl.formatMessage(m("network.bans.now_description"))}
      >
        {bans.isError ? (
          <LoadFailed error={bans.error} onRetry={() => void bans.refetch()} />
        ) : bans.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : list.length === 0 ? (
          <EmptyState
            icon={ShieldOff}
            title={intl.formatMessage(m("network.bans.none"))}
            description={intl.formatMessage(m("network.bans.none_description"))}
          />
        ) : (
          <Table aria-labelledby="network-bans">
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("network.bans.address"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bans.why"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bans.since"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bans.until"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.map((b) => (
                <TableRow key={`${b.jail}-${b.address}`}>
                  <TableCell>
                    <Mono className="font-medium text-sm">{b.address}</Mono>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5">
                      <span>{intl.formatMessage(m("network.jail"), { jail: b.jail })}</span>
                      {b.failures ? (
                        <span className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("network.bans.failures"), { count: b.failures })}
                        </span>
                      ) : null}
                      {b.reason ? (
                        <span className="text-muted-foreground text-xs">{b.reason}</span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    {b.bannedAt ? (
                      <When time={b.bannedAt} />
                    ) : (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("network.bans.unknown"))}
                      </span>
                    )}
                  </TableCell>
                  <TableCell>
                    <When time={b.until} />
                  </TableCell>
                  <TableCell className="text-end">
                    {canBan && kind && fw ? (
                      <Button
                        aria-haspopup="dialog"
                        variant="outline"
                        size="sm"
                        aria-label={intl.formatMessage(m("network.bans.lift_named"), {
                          address: b.address,
                        })}
                        onClick={() =>
                          changes.start({
                            type: "action",
                            kind,
                            resource: fw,
                            action: "unban",
                            input: { address: b.address },
                          })
                        }
                      >
                        {intl.formatMessage(m("network.bans.lift"))}
                      </Button>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {bans.hasNextPage ? (
          <Button
            variant="outline"
            className="self-center"
            busy={bans.isFetchingNextPage}
            onClick={() => void bans.fetchNextPage()}
          >
            {intl.formatMessage(m("network.bans.more"), {
              shown: list.length,
              total: bans.data?.pages[0]?.total ?? list.length,
            })}
          </Button>
        ) : null}
      </Section>
      <Section
        id="network-jails"
        title={intl.formatMessage(m("network.bans.watchers"))}
        description={intl.formatMessage(m("network.bans.watchers_description"))}
        actions={
          canBan && kind && fw ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              size="sm"
              onClick={() => changes.start({ type: "edit", kind, resource: fw })}
            >
              <Pencil aria-hidden="true" />
              {intl.formatMessage(m("network.change"))}
            </Button>
          ) : null
        }
      >
        {firewall.error ? (
          <LoadFailed error={firewall.error} onRetry={() => void firewall.refetch()} />
        ) : !firewall.items ? (
          <Skeleton className="h-32 w-full" />
        ) : !fw ? (
          <EmptyState title={intl.formatMessage(m("network.firewall.missing"))} />
        ) : (
          <div className="flex flex-col gap-4">
            <Table aria-labelledby="network-jails">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("network.bans.watcher"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("network.state"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("network.bans.rule"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("network.bans.length"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {jails.map((j) => (
                  <TableRow key={j.name}>
                    <TableCell className="font-medium">
                      {intl.formatMessage(m("network.jail"), { jail: j.name })}
                    </TableCell>
                    <TableCell>
                      <StatusDot
                        status={j.disabled ? "off" : "ok"}
                        label={intl.formatMessage(m("network.bans.watching"), {
                          on: j.disabled ? "no" : "yes",
                        })}
                      />
                    </TableCell>
                    <TableCell>
                      {intl.formatMessage(m("network.bans.rule_value"), {
                        count: j.maxRetry ?? 0,
                        minutes: Math.round((j.findTime ?? 0) / 60),
                      })}
                    </TableCell>
                    <TableCell>
                      <Duration seconds={j.banTime ?? 0} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.bans.escalate"))}
              </dt>
              <dd className="text-sm">
                {intl.formatMessage(m("network.bans.escalate_value"), {
                  on: fw.spec.bans.escalate === false ? "no" : "yes",
                })}
              </dd>
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.bans.ipv6"))}
              </dt>
              <dd className="text-sm">
                {intl.formatMessage(m("network.bans.ipv6_value"), {
                  bits: fw.spec.bans.ipv6Network || 64,
                })}
              </dd>
              <dt className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.bans.ignore"))}
              </dt>
              <dd>
                <Values values={[...(fw.spec.allow ?? []), ...(fw.spec.bans.ignore ?? [])]} />
              </dd>
            </dl>
          </div>
        )}
      </Section>
      {changes.dialog}
    </NetworkScreen>
  );
}

export default withNetworkMessages(BansScreen);
