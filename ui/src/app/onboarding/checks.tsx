import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { CheckCircle2, CircleAlert, CircleX } from "lucide-react";
import { type ReactNode, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import { type CheckInput, type NameCheck, runChecks } from "./api";
import { onboardingMessages as m } from "./messages";

/** Waits until a value has stayed the same for a moment, as someone types. */
function useSettled<T>(value: T, ms: number): T {
  const key = JSON.stringify(value);
  const [settled, setSettled] = useState(key);
  useEffect(() => {
    const timer = setTimeout(() => setSettled(key), ms);
    return () => clearTimeout(timer);
  }, [key, ms]);
  return JSON.parse(settled) as T;
}

/**
 * Runs the wizard's live checks once what they check has settled, keeping
 * what the last checks found while the next ones run, for what hasn't
 * changed since, such as a name left as it was: each check names what it
 * looked up, so what one found for a name no longer typed can be left out.
 */
export function useChecks(input: CheckInput, enabled = true) {
  const api = useApi();
  const settled = useSettled(input, 600);
  return useQuery({
    queryKey: ["setup", "checks", settled],
    queryFn: () => runChecks(api, settled),
    enabled,
    staleTime: 30_000,
    placeholderData: keepPreviousData,
    retry: false,
  });
}

export type Tone = "good" | "warning" | "problem" | "checking";

const icons = {
  good: <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" aria-hidden="true" />,
  warning: <CircleAlert className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden="true" />,
  problem: <CircleX className="mt-0.5 size-4 shrink-0 text-danger" aria-hidden="true" />,
  // A placeholder where the outcome's icon will be, as loading looks everywhere.
  checking: <Skeleton className="mt-0.5 size-4 shrink-0 rounded-full" />,
} satisfies Record<Tone, ReactNode>;

/** What one check found: good, a warning or a problem, with what to do about it. */
export function Outcome({
  tone,
  title,
  children,
}: {
  tone: Tone;
  title: ReactNode;
  children?: ReactNode;
}) {
  const intl = useIntl();
  return (
    <li className="flex gap-2" data-tone={tone}>
      {icons[tone]}
      <span className="sr-only">{intl.formatMessage(m.tone, { tone })}</span>
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium text-sm">{title}</p>
        {children ? <div className="text-muted-foreground text-sm">{children}</div> : null}
      </div>
    </li>
  );
}

const nameTones: Record<NameCheck["state"], Tone> = {
  here: "good",
  partly: "warning",
  elsewhere: "problem",
  missing: "problem",
  invalid: "problem",
  error: "warning",
};

/** What a name resolves to, compared with the server's addresses. */
export function NameOutcome({ check, ipv4 }: { check: NameCheck; ipv4?: string }) {
  const intl = useIntl();
  const addresses = intl.formatList(check.addresses ?? []);
  const values = { name: check.name, addresses, error: check.error ?? "", ipv4: ipv4 ?? "" };
  const help = {
    here: null,
    partly: intl.formatMessage(m.namePartlyHelp, values),
    elsewhere: intl.formatMessage(ipv4 ? m.namePointHelp : m.nameElsewhereHelp, values),
    missing: intl.formatMessage(ipv4 ? m.namePointHelp : m.nameMissingHelp, values),
    invalid: null,
    error: null,
  }[check.state];
  return (
    <Outcome
      tone={nameTones[check.state]}
      title={intl.formatMessage(m.nameState, { ...values, state: check.state })}
    >
      {help}
    </Outcome>
  );
}
