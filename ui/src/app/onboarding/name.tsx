import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { ErrorState } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { isOn, useModuleStates } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { type NameCheck, splitName } from "./api";
import { NameOutcome, Outcome, useChecks } from "./checks";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Nameservers = Schemas["DnsNameservers"];

/** Whether a name looks fully qualified enough to be worth looking up. */
const lookupable = (name: string) => /^[a-z0-9-]+(\.[a-z0-9-]+)+\.?$/i.test(name.trim());

/** A name as the name servers keep it, without the dot a fully qualified one may end in. */
const bare = (name: string) => name.trim().replace(/\.$/, "");

/** A name as the checks give back what they looked up: lowercase, without its final dot. */
const looked = (name: string) => bare(name).toLowerCase();

/** The name servers a domain starts with, ns1 and ns2 of it. */
const defaultNameservers = (domain: string) =>
  domain ? [`ns1.${domain}`, `ns2.${domain}`] : ["", ""];

/**
 * The server's name and, for a server that answers for its domains, its
 * name servers' names, each looked up as it is typed. A server with sites,
 * mail or domains has a fully qualified name; any other may have a short
 * one, which the computers of its own network reach it by. The name goes
 * in the network settings; the name servers in the DNS module's. The step's
 * one button saves whichever of them changed, the name first, each
 * previewed in turn, so nothing typed here is left behind when it ends.
 */
export default function NameStep({ wizard, onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  const states = useModuleStates();
  const dnsOn = isOn(states, "dns");
  // What these modules do for the internet goes by the server's full name.
  const full = dnsOn || isOn(states, "web") || isOn(states, "mail");
  const current = wizard.server.fqdn || wizard.server.hostname || "";
  const [fqdn, setFqdn] = useState(current);
  const { hostname, domain } = splitName(fqdn);
  const valid =
    /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(hostname) &&
    (domain.includes(".") || (!full && !fqdn.includes(".")));
  const settings = useQuery({
    queryKey: ["setup", "network-settings"],
    queryFn: () => unwrap(api.GET("/api/v1/network/settings")),
  });
  const saved = useQuery({
    queryKey: ["setup", "dns-nameservers"],
    enabled: dnsOn,
    queryFn: async (): Promise<Nameservers | null> => {
      // One being removed may still be listed beside the one after it.
      const page = await unwrap(
        api.GET("/api/v1/dns/nameservers", { params: { query: { limit: 10 } } }),
      );
      return page.items.find((s) => !s.deletedAt) ?? null;
    },
  });
  const savedHosts = saved.data?.spec.hosts ?? [];
  // Until they're edited, the fields show the name servers saved before,
  // or ns1 and ns2 of the domain typed above, following it as it changes.
  const [edited, setEdited] = useState<string[] | null>(null);
  const shown =
    savedHosts.length > 0
      ? savedHosts.map((h) => h.name).concat(["", ""].slice(savedHosts.length))
      : defaultNameservers(domain);
  const nameservers = edited ?? shown;
  const hosts = nameservers.map(bare).filter((n) => n !== "");
  const named = nameservers.map((n) => n.trim()).filter(lookupable);
  // A name in no domain, such as a short one, has nothing to look up.
  const look = valid && lookupable(fqdn);
  const checks = useChecks(
    { name: look ? fqdn.trim() : undefined, nameservers: dnsOn ? named : undefined },
    look || named.length > 0,
  );
  // The checks run once what's typed settles, and the last ones stay
  // meanwhile, so only what they found for the names in the fields shows,
  // and those they haven't found anything for yet are being checked.
  const checking = (names: string[], found: readonly NameCheck[]) => {
    const outcomes = names.map((n) => found.find((c) => c.name === looked(n)));
    return {
      outcomes: outcomes.filter((c) => c !== undefined),
      pending: !checks.isError && outcomes.includes(undefined),
    };
  };
  const nameChecks = checking(look ? [fqdn] : [], checks.data?.name ? [checks.data.name] : []);
  const nameserverChecks = checking(
    [...new Set(named.map(looked))],
    checks.data?.nameservers ?? [],
  );

  const existing = settings.data?.items?.[0];
  const nameChanged =
    splitName(current).hostname !== hostname || splitName(current).domain !== domain;
  const nameserverInvalid = nameservers.map((n) => n.trim() !== "" && !lookupable(n));
  // Saved name servers can be changed but not emptied here; with none
  // saved, empty fields leave the zones naming ns1 and ns2 of the domain.
  const nameserversMissing = saved.data != null && hosts.length === 0;
  const nameserversChanged =
    dnsOn &&
    (saved.data
      ? hosts.join(" ") !== savedHosts.map((h) => bare(h.name)).join(" ")
      : hosts.length > 0);
  const nameserversValid = !dnsOn || (!nameserverInvalid.includes(true) && !nameserversMissing);
  const ready = settings.isSuccess && (!dnsOn || saved.isSuccess);
  const changed = nameChanged || nameserversChanged;

  const saveNameRequest = (dryRun: boolean) =>
    existing
      ? unwrap(
          api.PUT("/api/v1/network/settings/{id}", {
            params: { path: { id: existing.id }, query: { dryRun } },
            body: { spec: { ...existing.spec, hostname, domain }, revision: existing.revision },
          }),
        )
      : unwrap(
          api.POST("/api/v1/network/settings", {
            params: { query: { dryRun } },
            body: { spec: { hostname, domain } },
          }),
        );
  // A name server that keeps its name keeps the addresses given for it.
  const nameserversSpec = {
    ...saved.data?.spec,
    hosts: hosts.map((name) => {
      const before = savedHosts.find((h) => bare(h.name) === name);
      return before?.addresses ? { name, addresses: before.addresses } : { name };
    }),
  };
  const saveNameserversRequest = (dryRun: boolean) =>
    saved.data
      ? unwrap(
          api.PUT("/api/v1/dns/nameservers/{id}", {
            params: { path: { id: saved.data.id }, query: { dryRun } },
            body: { spec: nameserversSpec, revision: saved.data.revision },
          }),
        )
      : unwrap(
          api.POST("/api/v1/dns/nameservers", {
            params: { query: { dryRun } },
            body: { spec: nameserversSpec },
          }),
        );

  // Each save goes on to the next once it's applied, or at once when its
  // preview finds nothing to change; the step is done after the last.
  const nameserversFlow = useChangeFlow({ onApplied: onDone });
  const saveNameservers = async () => {
    if (!nameserversChanged) {
      onDone();
    } else if ((await nameserversFlow.preview(saveNameserversRequest)) === "unchanged") {
      onDone();
    }
  };
  const nameFlow = useChangeFlow({ onApplied: () => void saveNameservers() });
  const save = async () => {
    if (!nameChanged) {
      await saveNameservers();
    } else if ((await nameFlow.preview(saveNameRequest)) === "unchanged") {
      await saveNameservers();
    }
  };

  const ipv4 = checks.data?.addresses.ipv4;
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-3" aria-labelledby="setup-name">
        <h3 id="setup-name" className="font-medium">
          {intl.formatMessage(m.nameTitle)}
        </h3>
        <Field
          label={intl.formatMessage(full ? m.nameLabel : m.shortNameLabel)}
          description={intl.formatMessage(full ? m.nameHelp : m.shortNameHelp)}
          // The name the server has already may be a short one, which it can keep.
          error={
            nameChanged && fqdn !== "" && !valid
              ? intl.formatMessage(full ? m.nameInvalid : m.shortNameInvalid)
              : undefined
          }
        >
          <Input
            value={fqdn}
            onChange={(e) => setFqdn(e.target.value)}
            placeholder={full ? "server1.example.com" : "server1"}
            translate="no"
            autoCapitalize="none"
            spellCheck={false}
          />
        </Field>
        <ul className="flex flex-col gap-2" aria-live="polite">
          {nameChecks.pending ? (
            <Outcome tone="checking" title={intl.formatMessage(m.checking)} />
          ) : null}
          {nameChecks.outcomes.map((check) => (
            <NameOutcome key={check.name} check={check} ipv4={ipv4} />
          ))}
        </ul>
        {settings.isError ? (
          <ErrorState
            title={intl.formatMessage(m.nameSettingsError)}
            error={settings.error}
            onRetry={() => void settings.refetch()}
          />
        ) : null}
      </section>
      {dnsOn ? (
        <section className="flex flex-col gap-3" aria-labelledby="setup-nameservers">
          <h3 id="setup-nameservers" className="font-medium">
            {intl.formatMessage(m.nameserversTitle)}
          </h3>
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.nameserversHelp)}</p>
          {saved.isError ? (
            <ErrorState
              title={intl.formatMessage(m.nameserversError)}
              error={saved.error}
              onRetry={() => void saved.refetch()}
            />
          ) : (
            <div className="grid gap-3 md:grid-cols-2">
              {nameservers.map((ns, i) => (
                <Field
                  // biome-ignore lint/suspicious/noArrayIndexKey: the fields are fixed, in order
                  key={i}
                  label={intl.formatMessage(m.nameserverLabel, { number: i + 1 })}
                  error={
                    nameserverInvalid[i]
                      ? intl.formatMessage(m.nameserverInvalid)
                      : i === 0 && nameserversMissing
                        ? intl.formatMessage(m.nameserversMissing)
                        : undefined
                  }
                >
                  <Input
                    value={ns}
                    disabled={saved.isPending}
                    onChange={(e) =>
                      setEdited(nameservers.map((v, j) => (j === i ? e.target.value : v)))
                    }
                    placeholder={`ns${i + 1}.example.com`}
                    autoCapitalize="none"
                    spellCheck={false}
                    translate="no"
                  />
                </Field>
              ))}
            </div>
          )}
          <ul className="flex flex-col gap-2" aria-live="polite">
            {nameserverChecks.outcomes.map((check) => (
              <NameOutcome key={check.name} check={check} ipv4={ipv4} />
            ))}
            {nameserverChecks.pending ? (
              <Outcome tone="checking" title={intl.formatMessage(m.checking)} />
            ) : null}
          </ul>
        </section>
      ) : null}
      <div className="flex flex-wrap gap-2">
        {changed ? (
          <Button
            disabled={
              !ready || (nameChanged && !valid) || (nameserversChanged && !nameserversValid)
            }
            busy={nameFlow.busy || nameserversFlow.busy}
            onClick={() => void save()}
          >
            {intl.formatMessage(m.nameSave)}
          </Button>
        ) : (
          <Button disabled={!nameserversValid} onClick={onDone}>
            {intl.formatMessage(dnsOn ? m.namesKeep : m.nameKeep)}
          </Button>
        )}
      </div>
      <ChangeDialog flow={nameFlow} />
      <ChangeDialog flow={nameserversFlow} />
    </div>
  );
}
