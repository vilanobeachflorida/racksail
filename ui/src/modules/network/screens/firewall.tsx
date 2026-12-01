import { Pencil, RefreshCw } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useKinds } from "@/app/screens/resources/kinds";
import { ResourceLink } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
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
import { type FirewallSpec, type FirewallStatus, kinds, type OpeningSpec } from "../api";
import { useNetworkChanges } from "../changes";
import { withNetworkMessages } from "../i18n";
import { LoadFailed, NetworkScreen } from "../layout";
import { Mono, Section, Values } from "../parts";
import { useTypedList } from "../resources";
import { m } from "../text";

/** A table of the firewall's settings, or what it says when there are none. */
function Rows({
  id,
  empty,
  head,
  rows,
}: {
  id: string;
  empty: string;
  head: string[];
  rows: { key: string; cells: ReactNode[] }[];
}) {
  if (rows.length === 0) {
    return <p className="text-muted-foreground text-sm">{empty}</p>;
  }
  return (
    <Table aria-labelledby={id}>
      <TableHeader>
        <TableRow>
          {head.map((h) => (
            <TableHead key={h}>{h}</TableHead>
          ))}
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((row) => (
          <TableRow key={row.key}>
            {row.cells.map((cell, i) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: a row's cells are its columns, which keep their order
              <TableCell key={i}>{cell}</TableCell>
            ))}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** /firewall: what the firewall lets in and why, and what it keeps out. */
function FirewallScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const f = useFormat();
  const changes = useNetworkChanges();
  const allKinds = useKinds().data ?? [];
  const firewall = useTypedList<FirewallSpec, FirewallStatus>(kinds.firewall);
  const openings = useTypedList<OpeningSpec, unknown>(kinds.opening);
  const fw = firewall.items?.[0];
  const kind = firewall.kind;
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  const header = (
    <>
      {kind && fw && allowed("network.firewall.update") ? (
        <>
          <Button
            aria-haspopup="dialog"
            variant="outline"
            onClick={() =>
              changes.start({ type: "action", kind, resource: fw, action: "refresh_countries" })
            }
          >
            <RefreshCw aria-hidden="true" />
            {t("network.firewall.refresh_countries")}
          </Button>
          <Button
            aria-haspopup="dialog"
            onClick={() => changes.start({ type: "edit", kind, resource: fw })}
          >
            <Pencil aria-hidden="true" />
            {t("network.firewall.edit")}
          </Button>
        </>
      ) : null}
    </>
  );
  let body: ReactNode;
  if (firewall.error) {
    body = <LoadFailed error={firewall.error} onRetry={() => void firewall.refetch()} />;
  } else if (!firewall.items) {
    body = <Skeleton className="h-64 w-full" />;
  } else if (!fw) {
    body = <EmptyState title={t("network.firewall.missing")} />;
  } else {
    const spec = fw.spec;
    const countries = fw.status?.countries;
    const blocked = countries?.blocked ?? {};
    body = (
      <>
        <Section
          id="network-open"
          title={t("network.firewall.open")}
          description={t("network.firewall.open_description")}
        >
          <Rows
            id="network-open"
            empty={t("network.firewall.nothing_open")}
            head={[
              t("network.firewall.ports"),
              t("network.firewall.from"),
              t("network.firewall.why"),
            ]}
            rows={(fw.status?.open ?? []).map((o) => ({
              key: `${o.source}-${o.protocol}-${o.ports}-${o.owner ?? o.module ?? ""}-${(o.to ?? []).join(",")}`,
              cells: [
                <Mono key="ports" className="text-sm">{`${o.ports}/${o.protocol}`}</Mono>,
                <Values key="from" values={o.from} none={t("network.firewall.anywhere")} />,
                <div key="why" className="flex flex-col gap-0.5">
                  <span>
                    {t("network.firewall.source", {
                      source: o.source,
                      module: o.module ?? "",
                    })}
                  </span>
                  {o.description ? (
                    <span className="text-muted-foreground text-xs">{o.description}</span>
                  ) : null}
                  {o.owner ? <ResourceLink id={o.owner} kinds={allKinds} /> : null}
                </div>,
              ],
            }))}
          />
        </Section>
        <Section
          id="network-access"
          title={t("network.firewall.access")}
          description={t("network.firewall.access_description")}
        >
          <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[max-content_1fr]">
            <dt className="text-muted-foreground text-sm">{t("network.firewall.ssh")}</dt>
            <dd className="flex flex-col gap-1">
              <span>{t("network.firewall.ssh_port", { port: spec.ssh.port ?? 22 })}</span>
              <Values values={spec.ssh.from} none={t("network.firewall.anywhere")} />
            </dd>
            <dt className="text-muted-foreground text-sm">{t("network.firewall.allow")}</dt>
            <dd>
              <Values values={spec.allow} />
            </dd>
            <dt className="text-muted-foreground text-sm">{t("network.firewall.deny")}</dt>
            <dd>
              <Values values={spec.deny} />
            </dd>
          </dl>
        </Section>
        <Section
          id="network-countries"
          title={t("network.firewall.countries")}
          description={t("network.firewall.countries_description")}
        >
          <div className="flex flex-col gap-3">
            {countries?.error ? (
              <Alert tone="warning" title={t("network.firewall.countries_failed")}>
                {countries.error}
              </Alert>
            ) : null}
            {spec.countries?.length ? (
              <ul className="flex flex-wrap gap-2">
                {spec.countries.map((code) => (
                  <li key={code}>
                    <Badge variant="outline">
                      {t("network.firewall.country", {
                        country: countryName(intl.locale, code),
                        count: blocked[code] ?? 0,
                      })}
                    </Badge>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-muted-foreground text-sm">{t("network.firewall.no_countries")}</p>
            )}
            {countries?.missing?.length ? (
              <p className="text-muted-foreground text-sm">
                {t("network.firewall.countries_missing", {
                  countries: intl.formatList(countries.missing),
                })}
              </p>
            ) : null}
            {countries?.updatedAt ? (
              <p className="text-muted-foreground text-xs">
                {t("network.firewall.countries_updated", {
                  registries: intl.formatList(countries.registries ?? []),
                  when: f.relative(new Date(countries.updatedAt)),
                })}
              </p>
            ) : (
              <p className="text-muted-foreground text-sm">
                {t("network.firewall.countries_not_downloaded")}
              </p>
            )}
          </div>
        </Section>
        <Section
          id="network-limits"
          title={t("network.firewall.rate_limits")}
          description={t("network.firewall.rate_limits_description")}
        >
          <Rows
            id="network-limits"
            empty={t("network.firewall.no_rate_limits")}
            head={[t("network.firewall.ports"), t("network.firewall.rate")]}
            rows={(spec.rateLimits ?? []).map((r) => ({
              key: `${r.protocol}-${r.port}`,
              cells: [
                <Mono key="port" className="text-sm">{`${r.port}/${r.protocol}`}</Mono>,
                t("network.firewall.rate_value", {
                  rate: r.rate,
                  per: r.per,
                  burst: r.burst ?? 0,
                }),
              ],
            }))}
          />
        </Section>
        <Section
          id="network-rules"
          title={t("network.firewall.rules")}
          description={t("network.firewall.rules_description")}
        >
          <Rows
            id="network-rules"
            empty={t("network.firewall.no_rules")}
            head={[
              t("network.firewall.rule"),
              t("network.firewall.ports"),
              t("network.firewall.from"),
              t("network.firewall.to"),
            ]}
            rows={(spec.rules ?? []).map((r) => ({
              key: r.name,
              cells: [
                <div key="name" className="flex flex-col gap-0.5">
                  <span className="font-medium">{r.name}</span>
                  <span className="text-muted-foreground text-xs">
                    {t("network.firewall.rule_action", { action: r.action })}
                  </span>
                </div>,
                <Values
                  key="ports"
                  values={(r.ports ?? []).map((p) => (r.protocol ? `${p}/${r.protocol}` : p))}
                  none={t("network.firewall.all_ports")}
                />,
                <Values key="from" values={r.from} none={t("network.firewall.anywhere")} />,
                <Values key="to" values={r.to} none={t("network.firewall.any_address")} />,
              ],
            }))}
          />
        </Section>
        <Section
          id="network-forwards"
          title={t("network.firewall.forwards")}
          description={t("network.firewall.forwards_description")}
        >
          <Rows
            id="network-forwards"
            empty={t("network.firewall.no_forwards")}
            head={[
              t("network.firewall.rule"),
              t("network.firewall.ports"),
              t("network.firewall.forward_to"),
              t("network.firewall.from"),
            ]}
            rows={(spec.forwards ?? []).map((f) => ({
              key: f.name,
              cells: [
                <span key="name" className="font-medium">
                  {f.name}
                </span>,
                <Mono key="ports" className="text-sm">{`${f.ports}/${f.protocol}`}</Mono>,
                <Mono key="to" className="text-sm">
                  {f.port ? `${f.address}:${f.port}` : f.address}
                </Mono>,
                <Values key="from" values={f.from} none={t("network.firewall.anywhere")} />,
              ],
            }))}
          />
        </Section>
        <Section
          id="network-openings"
          title={t("network.firewall.openings")}
          description={t("network.firewall.openings_description")}
        >
          {openings.error ? (
            <LoadFailed error={openings.error} onRetry={() => void openings.refetch()} />
          ) : !openings.items ? (
            <Skeleton className="h-16 w-full" />
          ) : (
            <Rows
              id="network-openings"
              empty={t("network.firewall.no_openings")}
              head={[t("network.firewall.owner"), t("network.firewall.ports")]}
              rows={openings.items.map((o) => ({
                key: o.id,
                cells: [
                  <ResourceLink key="owner" id={o.spec.owner} kinds={allKinds} />,
                  <ul key="ports" className="flex flex-col gap-1">
                    {(o.spec.openings ?? []).map((p) => (
                      <li key={p.name} className="flex flex-wrap items-center gap-2">
                        <Mono>{`${p.port}/${p.protocol}`}</Mono>
                        <span className="text-muted-foreground text-xs">{p.description}</span>
                      </li>
                    ))}
                  </ul>,
                ],
              }))}
            />
          )}
        </Section>
      </>
    );
  }
  return (
    <NetworkScreen
      title={m("network.firewall.title")}
      description={m("network.firewall.description")}
      kind={kinds.firewall}
      actions={header}
    >
      {body}
      {changes.dialog}
    </NetworkScreen>
  );
}

/** A country's name in the person's language, from its ISO 3166 code. */
function countryName(locale: string, code: string): string {
  try {
    return new Intl.DisplayNames([locale], { type: "region" }).of(code) ?? code;
  } catch {
    return code;
  }
}

export default withNetworkMessages(FirewallScreen);
