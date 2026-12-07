import { useIntl } from "react-intl";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { AccessChoice, CheckField } from "./checks";
import { WarningList } from "./components";
import { messages as m } from "./messages";
import {
  type ComposeSummary,
  maxNetworks,
  type OpeningChoice,
  portLabel,
  publishedPorts,
  type WebChoice,
  webChoices,
} from "./model";

// What a stack's forms show of what the panel read in its compose file:
// the new stack's (stack-form.tsx), which loads them once it asks the panel
// to read the file, and its settings' (stack-settings.tsx), which doesn't
// edit the file and so leaves the code editor to the form that does.

/** Which of a compose file's web interfaces to publish, and how. */
export function WebFields({
  summary,
  web,
  onChange,
}: {
  summary: ComposeSummary;
  web: Readonly<Record<string, WebChoice>>;
  onChange: (web: Record<string, WebChoice>) => void;
}) {
  const intl = useIntl();
  const choices = webChoices(summary);
  if (choices.length === 0) {
    return null;
  }
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.composeWeb)}</legend>
      <p className="text-muted-foreground text-xs">{intl.formatMessage(m.composeWebHelp)}</p>
      {choices.map(({ service, port }) => {
        const key = `${service}:${port}`;
        const choice = web[key] ?? { publish: false, host: "", access: "panel" as const };
        const update = (patch: Partial<WebChoice>) =>
          onChange({ ...web, [key]: { ...choice, ...patch } });
        return (
          <div key={key} className="flex flex-col gap-3">
            <CheckField
              checked={choice.publish}
              onChange={(publish) => update({ publish })}
              label={intl.formatMessage(m.composeWebService, { service, port })}
            />
            {choice.publish ? (
              <div className="flex flex-col gap-3 ps-6">
                <Field
                  label={intl.formatMessage(m.host)}
                  description={intl.formatMessage(m.hostHelp)}
                >
                  <Input
                    value={choice.host}
                    onChange={(e) => update({ host: e.target.value })}
                    spellCheck={false}
                    translate="no"
                    className="max-w-md"
                  />
                </Field>
                <AccessChoice value={choice.access} onChange={(access) => update({ access })} />
              </div>
            ) : null}
          </div>
        );
      })}
    </fieldset>
  );
}

/**
 * Which of the ports a compose file publishes the firewall lets others
 * reach, and who: everyone, or the networks named. bad lists the ports,
 * by port/protocol, whose networks to mark.
 */
export function OpeningFields({
  summary,
  openings,
  onChange,
  account,
  bad = [],
}: {
  summary: ComposeSummary;
  openings: Readonly<Record<string, OpeningChoice>>;
  onChange: (openings: Record<string, OpeningChoice>) => void;
  /** Whether the stack is an account's, whose ports open on the account's addresses. */
  account: boolean;
  bad?: readonly string[];
}) {
  const intl = useIntl();
  const ports = publishedPorts(summary);
  if (ports.length === 0) {
    return null;
  }
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.composeOpenings)}</legend>
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m.composeOpeningsHelp)}
        {account ? ` ${intl.formatMessage(m.composeOpeningsAccount)}` : null}
      </p>
      {ports.map((p) => {
        const key = `${p.port}/${p.protocol}`;
        const choice = openings[key] ?? { open: false, from: "" };
        const update = (patch: Partial<OpeningChoice>) =>
          onChange({ ...openings, [key]: { ...choice, ...patch } });
        return (
          <div key={key} className="flex flex-col gap-2">
            <CheckField
              checked={choice.open}
              onChange={(open) => update({ open })}
              label={intl.formatMessage(m.composeOpenPort, p)}
            />
            {choice.open ? (
              <Input
                value={choice.from}
                onChange={(e) => update({ from: e.target.value })}
                className="ms-6 max-w-md font-mono"
                spellCheck={false}
                autoComplete="off"
                translate="no"
                placeholder={intl.formatMessage(m.portFromEveryone)}
                aria-label={intl.formatMessage(m.composeOpenFrom, p)}
                {...(bad.includes(key) ? { "aria-invalid": true } : {})}
              />
            ) : null}
          </div>
        );
      })}
      {bad.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.composeOpenFromBad, { max: maxNetworks })}
        </p>
      ) : null}
    </fieldset>
  );
}

/** The services a compose file runs, as the panel read it. */
export function ComposeSummaryView({ summary }: { summary: ComposeSummary }) {
  const intl = useIntl();
  return (
    <div className="flex flex-col gap-3">
      <h3 className="font-medium text-sm">{intl.formatMessage(m.composeServices)}</h3>
      <Table aria-label={intl.formatMessage(m.composeServices)}>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m.colService)}</TableHead>
            <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
            <TableHead>{intl.formatMessage(m.colPorts)}</TableHead>
            <TableHead>{intl.formatMessage(m.colMounts)}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {(summary.services ?? []).map((s) => (
            <TableRow key={s.name}>
              <TableCell className="font-medium" translate="no">
                {s.name}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {s.image}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {(s.ports ?? []).map(portLabel).join(", ")}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {(s.mounts ?? []).join(", ")}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <WarningList title={intl.formatMessage(m.composeWarnings)} warnings={summary.warnings} />
    </div>
  );
}
