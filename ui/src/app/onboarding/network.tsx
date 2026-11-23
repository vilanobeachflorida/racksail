import { RefreshCw } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import type { Checks, Port } from "./api";
import { NameOutcome, Outcome, type Tone, useChecks } from "./checks";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

/**
 * The ports a router in front of the server forwards to it, as the checks
 * list them from what is on, with what serves each.
 */
function ForwardedPorts({ ports }: { ports: Port[] }) {
  const intl = useIntl();
  if (ports.length === 0) {
    return null;
  }
  return (
    <ul className="mt-1 flex flex-col" aria-label={intl.formatMessage(m.natPorts)}>
      {ports.map((p) => (
        <li key={`${p.protocol}/${p.port}`} className="font-mono text-xs">
          {intl.formatMessage(m.natPort, {
            port: String(p.port),
            protocol: p.protocol,
            service: p.for,
          })}
        </li>
      ))}
    </ul>
  );
}

function Addresses({ checks }: { checks: Checks }) {
  const intl = useIntl();
  const a = checks.addresses;
  const local = intl.formatList((a.local ?? []).map((l) => `${l.address} (${l.interface})`));
  const privateAddress = (a.local ?? []).find((l) => !l.public && !l.address.includes(":"));
  let tone: Tone = "good";
  let title = intl.formatMessage(m.publicAddress, { ipv4: a.ipv4 ?? "" });
  let help: ReactNode = intl.formatMessage(m.publicAddressHelp, { local });
  if (a.carrierNat) {
    tone = "problem";
    title = intl.formatMessage(m.carrierNat, { ipv4: a.ipv4 ?? "" });
    help = intl.formatMessage(m.carrierNatHelp);
  } else if (a.nat && a.ipv4) {
    tone = "warning";
    title = intl.formatMessage(m.nat, { ipv4: a.ipv4 });
    help = (
      <>
        {intl.formatMessage(m.natHelp, { local: privateAddress?.address ?? local, ipv4: a.ipv4 })}
        <ForwardedPorts ports={a.forward ?? []} />
      </>
    );
  } else if (!a.ipv4) {
    tone = "warning";
    title = intl.formatMessage(m.noPublicAddress);
    help = a.error ? intl.formatMessage(m.noPublicAddressError, { error: a.error }) : null;
  }
  return (
    <>
      <Outcome tone={tone} title={title}>
        {help}
      </Outcome>
      <Outcome
        tone={a.ipv6 ? "good" : "warning"}
        title={a.ipv6 ? intl.formatMessage(m.ipv6, { ipv6: a.ipv6 }) : intl.formatMessage(m.noIpv6)}
      >
        {a.ipv6 ? null : intl.formatMessage(m.noIpv6Help)}
      </Outcome>
    </>
  );
}

function Mail({ checks }: { checks: Checks }) {
  const intl = useIntl();
  const mail = checks.mail;
  if (!mail) {
    return null;
  }
  return mail.open ? (
    <Outcome tone="good" title={intl.formatMessage(m.mailOpen)}>
      {mail.greeting}
    </Outcome>
  ) : (
    <Outcome tone="problem" title={intl.formatMessage(m.mailBlocked)}>
      {intl.formatMessage(m.mailBlockedHelp, { error: mail.error ?? "" })}
    </Outcome>
  );
}

function Reverse({ checks, name }: { checks: Checks; name: string }) {
  const intl = useIntl();
  return (
    <>
      {(checks.reverse ?? []).map((r) => {
        const names = intl.formatList(r.names ?? []);
        const tone: Tone =
          r.state === "match" ? "good" : r.state === "error" ? "warning" : "problem";
        return (
          <Outcome
            key={r.address}
            tone={tone}
            title={intl.formatMessage(m.reverseState, {
              state: r.state,
              address: r.address,
              names,
              name,
              error: r.error ?? "",
            })}
          >
            {r.state === "match" || r.state === "error"
              ? null
              : intl.formatMessage(m.reverseHelp, {
                  address: r.address,
                  name: name || "server1.example.com",
                })}
          </Outcome>
        );
      })}
    </>
  );
}

/**
 * How the internet sees the server: its public address and whether NAT is
 * in the way, whether its name points at it, whether its provider lets
 * mail out on port 25 and whether its addresses' reverse DNS names it.
 * Nothing changes here; the step says what to ask the provider for.
 */
export default function NetworkStep({ wizard, onDone }: StepProps) {
  const intl = useIntl();
  const name = wizard.server.fqdn ?? "";
  const checks = useChecks({ name: name.includes(".") ? name : undefined, mail: true });
  return (
    <div className="flex flex-col gap-4">
      {checks.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : checks.isError ? (
        <ErrorState
          title={intl.formatMessage(m.checksFailed)}
          error={checks.error}
          onRetry={() => void checks.refetch()}
        />
      ) : (
        <ul className="flex flex-col gap-3" aria-live="polite">
          <Addresses checks={checks.data} />
          {checks.data.name ? (
            <NameOutcome check={checks.data.name} ipv4={checks.data.addresses.ipv4} />
          ) : null}
          <Mail checks={checks.data} />
          <Reverse checks={checks.data} name={name} />
        </ul>
      )}
      <div className="flex flex-wrap gap-2">
        <Button onClick={onDone}>{intl.formatMessage(m.continue)}</Button>
        <Button variant="outline" busy={checks.isFetching} onClick={() => void checks.refetch()}>
          <RefreshCw aria-hidden="true" />
          {intl.formatMessage(m.checkAgain)}
        </Button>
      </div>
    </div>
  );
}
