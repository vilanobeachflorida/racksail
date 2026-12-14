import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { words as designWords, useDesignIntl } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { moveKind, type Server, useClusterKind } from "./api";
import { m } from "./m";
import { PanelOnlyNote, useChange, usePanelOnly } from "./parts";

/** The value the server picker uses for the panel's own server. */
const panelValue = "panel";

/**
 * Starts moving an account to another server: who moves, where to, how
 * short its DNS records are kept and whether the cutover waits, previewed
 * before anything is copied.
 */
export function MoveForm({
  accounts,
  account: fixed,
  from,
  servers,
  onStarted,
}: {
  /** The accounts to pick from, by ID; left out when the account is given. */
  accounts?: ReadonlyMap<string, string>;
  account?: string;
  /** The server the account runs on now; empty for the panel's own. */
  from?: string;
  servers: readonly Server[];
  onStarted?: () => void;
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const choose = design.formatMessage(designWords.formEnum);
  const requiredLabel = design.formatMessage(designWords.formRequiredMark);
  const api = useApi();
  const kind = useClusterKind(moveKind);
  const change = useChange();
  const [account, setAccount] = useState(fixed ?? "");
  const [to, setTo] = useState("");
  const [ttl, setTtl] = useState("300");
  const [cutover, setCutover] = useState<"manual" | "auto">("manual");
  const panelOnly = usePanelOnly();
  const joined = servers.filter((s) => !s.deletedAt && s.status?.joinedAt);
  const target = joined.find((s) => s.id === to);
  // An account picked here may run anywhere, so the panel's own server is
  // offered too; one that runs there already is refused when previewed.
  const targets = [
    ...(fixed === undefined || from
      ? [{ value: panelValue, label: t(m("cluster.moves.panel")) }]
      : []),
    // Only a server on the panel's release can put a moving account's
    // files in place.
    ...joined
      .filter(
        (s) =>
          s.id !== from &&
          (s.spec.roles ?? []).includes("web") &&
          (!s.status?.skew || s.status.skew === "same"),
      )
      .map((s) => ({ value: s.id, label: s.spec.name })),
  ];
  const ttlValue = Number(ttl);
  const ttlBad = ttl !== "" && (!Number.isInteger(ttlValue) || ttlValue < 30 || ttlValue > 3600);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || account === "" || to === "" || ttlBad) {
      return;
    }
    const spec = {
      account,
      ...(to === panelValue ? {} : { to }),
      ...(ttl !== "" ? { ttl: ttlValue } : {}),
      cutover,
    };
    change.start(t(m("cluster.moves.changeTitle")), t(m("cluster.moves.changeHelp")), {
      send: async (options) => {
        const out = await createResource(api, kind, { spec }, options);
        if (!options.dryRun) {
          onStarted?.();
        }
        return out;
      },
    });
  };

  if (targets.length === 0) {
    return <p className="text-muted-foreground text-sm">{t(m("cluster.moves.noTarget"))}</p>;
  }
  return (
    <>
      <Form className="flex flex-col gap-5" onSubmit={submit}>
        {fixed === undefined ? (
          <Field
            label={t(m("cluster.moves.account"))}
            check={account ? undefined : choose}
            required
            requiredLabel={requiredLabel}
          >
            {(control) => (
              <Select value={account} onValueChange={setAccount}>
                <SelectTrigger {...control}>
                  <SelectValue placeholder={t(m("cluster.moves.pickAccount"))} />
                </SelectTrigger>
                <SelectContent>
                  {[...(accounts ?? new Map<string, string>())].map(([id, name]) => (
                    <SelectItem key={id} value={id}>
                      {name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
        ) : null}
        <Field
          label={t(m("cluster.moves.to"))}
          check={to ? undefined : choose}
          required
          requiredLabel={requiredLabel}
        >
          {(control) => (
            <Select value={to} onValueChange={setTo}>
              <SelectTrigger {...control}>
                <SelectValue placeholder={t(m("cluster.moves.pickServer"))} />
              </SelectTrigger>
              <SelectContent>
                {targets.map((s) => (
                  <SelectItem key={s.value} value={s.value}>
                    {s.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
        {target ? (
          <PanelOnlyNote
            title={t(m("cluster.panelOnly.account"), { name: target.spec.name })}
            items={panelOnly}
          />
        ) : null}
        <div className="grid gap-5 sm:grid-cols-2">
          <Field
            label={t(m("cluster.moves.ttl"))}
            description={t(m("cluster.moves.ttlHelp"))}
            error={ttlBad ? t(m("cluster.moves.ttlBad")) : undefined}
          >
            <Input
              type="number"
              min={30}
              max={3600}
              value={ttl}
              onChange={(e) => setTtl(e.target.value)}
            />
          </Field>
          <Field
            label={t(m("cluster.moves.cutover"))}
            description={t(m("cluster.moves.cutoverHelp"))}
          >
            {(control) => (
              <Select value={cutover} onValueChange={(v) => setCutover(v as "manual" | "auto")}>
                <SelectTrigger {...control}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="manual">{t(m("cluster.moves.cutoverManual"))}</SelectItem>
                  <SelectItem value="auto">{t(m("cluster.moves.cutoverAuto"))}</SelectItem>
                </SelectContent>
              </Select>
            )}
          </Field>
        </div>
        <div>
          <Button type="submit" disabled={!kind}>
            {t(m("cluster.moves.submit"))}
          </Button>
        </div>
      </Form>
      {change.dialog}
    </>
  );
}
