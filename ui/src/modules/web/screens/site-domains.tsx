import { Link } from "@tanstack/react-router";
import { CircleCheck, CircleDashed, MoreHorizontal, Plus, RefreshCw } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction, updateResource } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import {
  Badge,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import { type DomainStatus, type Site, type SiteSpec, useSiteDNS } from "../api";
import { m } from "../messages";
import { Section } from "../parts";

const domainPattern = /^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;
const wwwModes = ["apex", "www", "both", "off"] as const;

type Domain = NonNullable<SiteSpec["domains"]>[number];

/** Where a domain's verification file goes, from its token. */
export function verificationFile(domain: string, token: string): string {
  return `http://${domain}/.well-known/racksail-verification/${token.replace(/^racksail-verification=/, "")}`;
}

/** The site's domains: whether each is verified and points here, and the records to make. */
export function Domains({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const [adding, setAdding] = useState("");
  const [invalid, setInvalid] = useState(false);
  const [checkRecords, setCheckRecords] = useState(false);
  const dns = useSiteDNS(site.id, checkRecords);
  const mayUpdate = allowed(`${kind.name}.update`);
  const domains = site.spec.domains ?? [];
  const status = new Map((site.status?.domains ?? []).map((d) => [d.name, d]));

  const change = (spec: SiteSpec) =>
    void flow.preview((dryRun) =>
      updateResource(api, kind, site.id, { spec, revision: site.revision }, { dryRun }),
    );
  const changeDomains = (next: Domain[]) => change({ ...site.spec, domains: next });
  const add = (e: FormEvent) => {
    e.preventDefault();
    const name = adding.trim().toLowerCase().replace(/\.$/, "");
    if (!domainPattern.test(name) || domains.some((d) => d.name === name)) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    setAdding("");
    changeDomains([...domains, { name }]);
  };

  return (
    <div className="flex flex-col gap-8">
      <Section
        title={intl.formatMessage(m("web.domains.title"))}
        description={intl.formatMessage(m("web.domains.help"))}
        actions={
          allowed(`${kind.name}.verify_domains`) && domains.length > 0 ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              busy={flow.busy}
              onClick={() =>
                void flow.preview((dryRun) =>
                  runAction(api, kind, site.id, "verify_domains", undefined, { dryRun }),
                )
              }
            >
              <RefreshCw aria-hidden="true" />
              {intl.formatMessage(m("web.domains.check"))}
            </Button>
          ) : null
        }
      >
        {domains.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.domains.none"), { url: site.status?.url ?? "" })}
          </p>
        ) : (
          <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {domains.map((d, i) => (
              <DomainRow
                key={d.name}
                domain={d}
                main={i === 0}
                status={status.get(d.name)}
                mayUpdate={mayUpdate}
                onMakeMain={() =>
                  changeDomains([{ ...d, redirect: false }, ...domains.filter((_, j) => j !== i)])
                }
                onRedirect={(redirect) =>
                  changeDomains(domains.map((x, j) => (j === i ? { ...x, redirect } : x)))
                }
                onRemove={() => changeDomains(domains.filter((_, j) => j !== i))}
              />
            ))}
          </ul>
        )}
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("web.domains.certificates"))}{" "}
          {allowed("web.certificate.create") ? (
            <Link to="/web/certificates/new" className="text-primary hover:underline">
              {intl.formatMessage(m("web.domains.upload"))}
            </Link>
          ) : null}
        </p>
        {mayUpdate ? (
          <Form className="flex flex-wrap items-start gap-2" onSubmit={add}>
            <div className="flex min-w-64 flex-1 flex-col gap-1">
              <Input
                value={adding}
                onChange={(e) => setAdding(e.target.value)}
                translate="no"
                placeholder="example.com"
                aria-label={intl.formatMessage(m("web.domains.add"))}
                aria-invalid={invalid}
              />
              {invalid ? (
                <p className="text-danger text-xs">
                  {intl.formatMessage(m("web.domains.invalid"))}
                </p>
              ) : null}
            </div>
            <Button type="submit" variant="outline">
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("web.domains.add"))}
            </Button>
            <Select
              value={site.spec.www ?? "apex"}
              onValueChange={(www) => change({ ...site.spec, www: www as SiteSpec["www"] })}
            >
              <SelectTrigger className="w-64" aria-label={intl.formatMessage(m("web.domains.www"))}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {wwwModes.map((w) => (
                  <SelectItem key={w} value={w}>
                    {intl.formatMessage(m("web.domains.wwwMode"), { mode: w })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Form>
        ) : null}
      </Section>

      <Section
        title={intl.formatMessage(m("web.domains.records"))}
        description={intl.formatMessage(m("web.domains.recordsHelp"))}
        actions={
          checkRecords ? null : (
            <Button aria-expanded={false} variant="outline" onClick={() => setCheckRecords(true)}>
              {intl.formatMessage(m("web.domains.lookUp"))}
            </Button>
          )
        }
      >
        {!checkRecords ? null : dns.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="text-muted-foreground text-xs">
                <tr>
                  <th className="py-2 text-start font-medium">
                    {intl.formatMessage(m("web.domains.recordName"))}
                  </th>
                  <th className="py-2 text-start font-medium">
                    {intl.formatMessage(m("web.domains.recordType"))}
                  </th>
                  <th className="py-2 text-start font-medium">
                    {intl.formatMessage(m("web.domains.recordValue"))}
                  </th>
                  <th className="py-2 text-start font-medium">
                    {intl.formatMessage(m("web.domains.recordState"))}
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {(dns.data?.records ?? []).map((r) => (
                  <tr key={`${r.name}${r.type}${r.value}`}>
                    <td className="break-all py-2 pe-2 font-mono text-xs">{r.name}</td>
                    <td className="py-2 pe-2">{r.type}</td>
                    <td className="break-all py-2 pe-2 font-mono text-xs">{r.value}</td>
                    <td className="py-2">
                      {r.hosted ? (
                        <Badge variant="neutral">
                          {intl.formatMessage(m("web.domains.hosted"))}
                        </Badge>
                      ) : r.conflicts?.length ? (
                        <span className="flex flex-col items-start gap-1">
                          <Badge variant="warning">
                            {intl.formatMessage(m("web.domains.conflict"))}
                          </Badge>
                          <span className="text-muted-foreground text-xs">
                            {intl.formatMessage(m("web.domains.conflictWith"), {
                              records: r.conflicts.map((c) => `${c.type} ${c.value}`).join(", "),
                            })}
                          </span>
                        </span>
                      ) : r.found ? (
                        <Badge variant="success">
                          {intl.formatMessage(m("web.domains.found"))}
                        </Badge>
                      ) : (
                        <Badge variant="warning">
                          {intl.formatMessage(m("web.domains.missing"))}
                        </Badge>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Section>
      <ChangeDialog flow={flow} />
    </div>
  );
}

/** One domain: how it is verified, whether it points here, and what can be done with it. */
function DomainRow({
  domain,
  main,
  status,
  mayUpdate,
  onMakeMain,
  onRedirect,
  onRemove,
}: {
  domain: Domain;
  main: boolean;
  status: DomainStatus | undefined;
  mayUpdate: boolean;
  onMakeMain: () => void;
  onRedirect: (redirect: boolean) => void;
  onRemove: () => void;
}) {
  const intl = useIntl();
  const verified = Boolean(status?.verified);
  return (
    <li className="flex flex-col gap-2 p-3">
      <div className="flex flex-wrap items-center gap-3">
        {verified ? (
          <CircleCheck className="size-4 text-success" aria-hidden="true" />
        ) : (
          <CircleDashed className="size-4 text-muted-foreground" aria-hidden="true" />
        )}
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="truncate font-medium text-sm">{domain.name}</span>
          <span className="text-muted-foreground text-xs">
            {verified
              ? intl.formatMessage(m("web.domains.verified"), { method: status?.method || "dns" })
              : intl.formatMessage(m("web.domains.unverified"))}
          </span>
        </span>
        {main ? <Badge variant="outline">{intl.formatMessage(m("web.domains.main"))}</Badge> : null}
        {domain.redirect ? (
          <Badge variant="neutral">{intl.formatMessage(m("web.domains.redirects"))}</Badge>
        ) : null}
        {!status?.checkedAt ? null : status.pointing ? (
          <Badge variant="success">{intl.formatMessage(m("web.domains.pointing"))}</Badge>
        ) : (
          <Badge variant="warning">{intl.formatMessage(m("web.domains.notPointing"))}</Badge>
        )}
        {mayUpdate ? (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={intl.formatMessage(m("web.domains.more"), { domain: domain.name })}
              >
                <MoreHorizontal aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {main ? null : (
                <DropdownMenuItem onSelect={onMakeMain}>
                  {intl.formatMessage(m("web.domains.makeMain"))}
                </DropdownMenuItem>
              )}
              {main ? null : (
                <DropdownMenuItem onSelect={() => onRedirect(!domain.redirect)}>
                  {intl.formatMessage(
                    domain.redirect ? m("web.domains.serve") : m("web.domains.redirect"),
                  )}
                </DropdownMenuItem>
              )}
              {main ? null : <DropdownMenuSeparator />}
              <DropdownMenuItem className="text-danger" onSelect={onRemove}>
                {intl.formatMessage(m("web.domains.remove"), { domain: domain.name })}
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        ) : null}
      </div>
      {!verified && status?.token ? <Verify domain={domain.name} token={status.token} /> : null}
    </li>
  );
}

/** The ways to show the domain is yours, folded until someone asks. */
function Verify({ domain, token }: { domain: string; token: string }) {
  const intl = useIntl();
  const [open, setOpen] = useState(false);
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="ps-7">
      <CollapsibleTrigger className="text-primary text-xs hover:underline">
        {intl.formatMessage(m("web.domains.how"))}
      </CollapsibleTrigger>
      <CollapsibleContent className="flex flex-col gap-3 pt-2 text-sm">
        <div className="flex flex-col gap-1">
          <p>{intl.formatMessage(m("web.domains.byTXT"))}</p>
          <dl className="grid gap-1 rounded-md bg-muted p-2 font-mono text-xs sm:grid-cols-[auto_1fr]">
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("web.domains.recordName"))}
            </dt>
            <dd className="break-all">{`_racksail-verification.${domain}`}</dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("web.domains.recordType"))}
            </dt>
            <dd>TXT</dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("web.domains.recordValue"))}
            </dt>
            <dd className="break-all">{token}</dd>
          </dl>
        </div>
        <div className="flex flex-col gap-1">
          <p>{intl.formatMessage(m("web.domains.byFile"))}</p>
          <p className="break-all rounded-md bg-muted p-2 font-mono text-xs">
            {verificationFile(domain, token)}
          </p>
        </div>
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("web.domains.byPointing"))}
        </p>
      </CollapsibleContent>
    </Collapsible>
  );
}
