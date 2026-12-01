import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { isOn, useModuleStates } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { splitName } from "./api";
import { NameOutcome, Outcome, useChecks } from "./checks";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

/** Whether a name looks fully qualified enough to be worth looking up. */
const lookupable = (name: string) => /^[a-z0-9-]+(\.[a-z0-9-]+)+\.?$/i.test(name.trim());

/**
 * The server's fully qualified name and, for a server that answers for its
 * domains, its name servers' names, each looked up as it is typed. The name
 * goes in the network settings; the name servers in the DNS module's.
 */
export default function NameStep({ wizard, onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  const states = useModuleStates();
  const dnsOn = isOn(states, "dns");
  const current = wizard.server.fqdn || wizard.server.hostname || "";
  const [fqdn, setFqdn] = useState(current);
  const { hostname, domain } = splitName(fqdn);
  const [nameservers, setNameservers] = useState(() => {
    const d = splitName(current).domain;
    return d ? [`ns1.${d}`, `ns2.${d}`] : ["", ""];
  });
  const named = nameservers.map((n) => n.trim()).filter(lookupable);
  const checks = useChecks(
    { name: lookupable(fqdn) ? fqdn.trim() : undefined, nameservers: dnsOn ? named : undefined },
    lookupable(fqdn) || named.length > 0,
  );
  const settings = useQuery({
    queryKey: ["setup", "network-settings"],
    queryFn: () => unwrap(api.GET("/api/v1/network/settings")),
  });
  const nameFlow = useChangeFlow({ onApplied: onDone });
  const nsFlow = useChangeFlow();
  const existing = settings.data?.items?.[0];
  const unchanged =
    splitName(current).hostname === hostname && splitName(current).domain === domain;
  const valid = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(hostname) && domain.includes(".");
  const saveName = () =>
    nameFlow.preview((dryRun) =>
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
          ),
    );
  const saveNameservers = () =>
    nsFlow.preview((dryRun) =>
      unwrap(
        api.POST("/api/v1/dns/nameservers", {
          params: { query: { dryRun } },
          body: { spec: { hosts: named.map((name) => ({ name: name.replace(/\.$/, "") })) } },
        }),
      ),
    );
  const ipv4 = checks.data?.addresses.ipv4;
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-3" aria-labelledby="setup-name">
        <h3 id="setup-name" className="font-medium">
          {intl.formatMessage(m.nameTitle)}
        </h3>
        <Field
          label={intl.formatMessage(m.nameLabel)}
          description={intl.formatMessage(m.nameHelp)}
          error={fqdn !== "" && !valid ? intl.formatMessage(m.nameInvalid) : undefined}
        >
          <Input
            value={fqdn}
            onChange={(e) => setFqdn(e.target.value)}
            placeholder="server1.example.com"
            translate="no"
            autoCapitalize="none"
            spellCheck={false}
            translate="no"
          />
        </Field>
        <ul className="flex flex-col gap-2" aria-live="polite">
          {checks.isFetching && !checks.data ? (
            <Outcome tone="checking" title={intl.formatMessage(m.checking)} />
          ) : null}
          {checks.data?.name ? <NameOutcome check={checks.data.name} ipv4={ipv4} /> : null}
        </ul>
        <div className="flex flex-wrap gap-2">
          {unchanged ? (
            <Button onClick={onDone}>{intl.formatMessage(m.nameKeep)}</Button>
          ) : (
            <Button disabled={!valid} busy={nameFlow.busy} onClick={() => void saveName()}>
              {intl.formatMessage(m.nameSave)}
            </Button>
          )}
        </div>
      </section>
      {dnsOn ? (
        <section className="flex flex-col gap-3" aria-labelledby="setup-nameservers">
          <h3 id="setup-nameservers" className="font-medium">
            {intl.formatMessage(m.nameserversTitle)}
          </h3>
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.nameserversHelp)}</p>
          <div className="grid gap-3 md:grid-cols-2">
            {nameservers.map((ns, i) => (
              <Field
                // biome-ignore lint/suspicious/noArrayIndexKey: the fields are fixed, in order
                key={i}
                label={intl.formatMessage(m.nameserverLabel, { number: i + 1 })}
              >
                <Input
                  value={ns}
                  onChange={(e) =>
                    setNameservers(nameservers.map((v, j) => (j === i ? e.target.value : v)))
                  }
                  placeholder={`ns${i + 1}.example.com`}
                  autoCapitalize="none"
                  spellCheck={false}
                  translate="no"
                />
              </Field>
            ))}
          </div>
          <ul className="flex flex-col gap-2" aria-live="polite">
            {(checks.data?.nameservers ?? []).map((check) => (
              <NameOutcome key={check.name} check={check} ipv4={ipv4} />
            ))}
          </ul>
          <div>
            <Button
              variant="outline"
              disabled={named.length === 0}
              busy={nsFlow.busy}
              onClick={() => void saveNameservers()}
            >
              {intl.formatMessage(m.nameserversSave)}
            </Button>
          </div>
        </section>
      ) : null}
      <ChangeDialog flow={nameFlow} />
      <ChangeDialog flow={nsFlow} />
    </div>
  );
}
