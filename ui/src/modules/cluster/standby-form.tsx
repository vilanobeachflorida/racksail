import { type FormEvent, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { useApi } from "@/lib/api/context";
import { type Server, standbyKind, useClusterKind } from "./api";
import { m } from "./m";
import { useChange } from "./parts";

const namePattern = /^[a-z0-9][a-z0-9-]{0,62}$/;
const panelValue = "panel";
/** The value the destination picker uses for none. */
const noDestination = "none";

/** The resources of another module's kind, by ID with the field that names them. */
function useNamed(kindName: string, field: string): { id: string; name: string }[] {
  const kind = useClusterKind(kindName);
  const list = useResourceList(kind);
  return useMemo(
    () =>
      (list.data?.items ?? [])
        .filter((r) => !r.deletedAt)
        .map((r) => {
          const spec = r.spec as Record<string, unknown>;
          return {
            id: r.id,
            name: typeof spec[field] === "string" ? (spec[field] as string) : r.id,
          };
        }),
    [list.data, field],
  );
}

/**
 * Pairs a server with a warm standby: which server is copied, which keeps
 * the copies, how often, and how traffic reaches the standby when it takes
 * over, previewed before anything is copied.
 */
export function StandbyForm({
  servers,
  onAdded,
}: {
  servers: readonly Server[];
  onAdded?: () => void;
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const states = useModuleStates();
  const kind = useClusterKind(standbyKind);
  const change = useChange();
  const addresses = useNamed("network.address", "address");
  const providers = useNamed("network.failover_provider", "name");
  const destinations = useNamed("backups.destination", "name");
  const [name, setName] = useState("");
  const [primary, setPrimary] = useState(panelValue);
  const [standby, setStandby] = useState("");
  const [every, setEvery] = useState("15");
  const [keep, setKeep] = useState("3");
  const [method, setMethod] = useState<"dns" | "floating-ip">("dns");
  const [address, setAddress] = useState("");
  const [provider, setProvider] = useState("");
  const [automatic, setAutomatic] = useState(false);
  const [after, setAfter] = useState("5");
  const [destination, setDestination] = useState(noDestination);
  const joined = servers.filter((s) => !s.deletedAt && s.status?.joinedAt);
  const nameBad = name !== "" && !namePattern.test(name);
  const floatingMissing = method === "floating-ip" && (address === "" || provider === "");
  const ready =
    kind && namePattern.test(name) && standby !== "" && standby !== primary && !floatingMissing;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || !ready) {
      return;
    }
    const spec = {
      name,
      ...(primary === panelValue ? {} : { primary }),
      standby,
      ...(Number(every) > 0 ? { everyMinutes: Number(every) } : {}),
      ...(Number(keep) > 0 ? { keep: Number(keep) } : {}),
      ...(destination !== noDestination ? { destination } : {}),
      failover: {
        method,
        ...(method === "floating-ip" ? { address, provider } : {}),
        ...(automatic
          ? { automatic, ...(Number(after) > 0 ? { afterMinutes: Number(after) } : {}) }
          : {}),
      },
    };
    change.start(
      t(m("cluster.standby.changeTitle"), { name }),
      t(m("cluster.standby.changeHelp")),
      {
        send: async (options) => {
          const out = await createResource(api, kind, { spec }, options);
          if (!options.dryRun) {
            onAdded?.();
          }
          return out;
        },
      },
    );
  };

  if (joined.length === 0) {
    return <p className="text-muted-foreground text-sm">{t(m("cluster.standby.noServer"))}</p>;
  }
  return (
    <>
      <Form className="flex flex-col gap-5" onSubmit={submit}>
        <Field
          label={t(m("cluster.standby.name"))}
          description={t(m("cluster.standby.nameHelp"))}
          error={nameBad ? t(m("cluster.standby.nameBad")) : undefined}
          required
        >
          <Input
            value={name}
            onChange={(e) => setName(e.target.value.toLowerCase())}
            autoComplete="off"
            required
          />
        </Field>
        <div className="grid gap-5 sm:grid-cols-2">
          <Field
            label={t(m("cluster.standby.primary"))}
            description={t(m("cluster.standby.primaryHelp"))}
          >
            {(control) => (
              <Select value={primary} onValueChange={setPrimary}>
                <SelectTrigger {...control}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={panelValue}>{t(m("cluster.moves.panel"))}</SelectItem>
                  {joined.map((s) => (
                    <SelectItem key={s.id} value={s.id}>
                      {s.spec.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
          <Field
            label={t(m("cluster.standby.standby"))}
            description={t(m("cluster.standby.standbyHelp"))}
            required
          >
            {(control) => (
              <Select value={standby} onValueChange={setStandby}>
                <SelectTrigger {...control}>
                  <SelectValue placeholder={t(m("cluster.moves.pickServer"))} />
                </SelectTrigger>
                <SelectContent>
                  {joined
                    .filter((s) => s.id !== primary)
                    .map((s) => (
                      <SelectItem key={s.id} value={s.id}>
                        {s.spec.name}
                      </SelectItem>
                    ))}
                </SelectContent>
              </Select>
            )}
          </Field>
          <Field
            label={t(m("cluster.standby.every"))}
            description={t(m("cluster.standby.everyHelp"))}
          >
            <Input
              type="number"
              min={5}
              max={1440}
              value={every}
              onChange={(e) => setEvery(e.target.value)}
            />
          </Field>
          <Field
            label={t(m("cluster.standby.keep"))}
            description={t(m("cluster.standby.keepHelp"))}
          >
            <Input
              type="number"
              min={1}
              max={30}
              value={keep}
              onChange={(e) => setKeep(e.target.value)}
            />
          </Field>
        </div>
        <Field
          label={t(m("cluster.standby.method"))}
          description={t(m("cluster.standby.methodHelp"))}
        >
          {(control) => (
            <Select value={method} onValueChange={(v) => setMethod(v as "dns" | "floating-ip")}>
              <SelectTrigger {...control}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="dns">{t(m("cluster.standby.methodDns"))}</SelectItem>
                <SelectItem value="floating-ip">
                  {t(m("cluster.standby.methodFloating"))}
                </SelectItem>
              </SelectContent>
            </Select>
          )}
        </Field>
        {method === "dns" && !isOn(states, "dns") ? (
          <Alert tone="warning">{t(m("cluster.standby.noDns"))}</Alert>
        ) : null}
        {method === "floating-ip" ? (
          <div className="grid gap-5 sm:grid-cols-2">
            <Field label={t(m("cluster.standby.address"))} required>
              {(control) => (
                <Select value={address} onValueChange={setAddress}>
                  <SelectTrigger {...control}>
                    <SelectValue placeholder={t(m("cluster.standby.pick"))} />
                  </SelectTrigger>
                  <SelectContent>
                    {addresses.map((a) => (
                      <SelectItem key={a.id} value={a.id}>
                        {a.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
            <Field label={t(m("cluster.standby.provider"))} required>
              {(control) => (
                <Select value={provider} onValueChange={setProvider}>
                  <SelectTrigger {...control}>
                    <SelectValue placeholder={t(m("cluster.standby.pick"))} />
                  </SelectTrigger>
                  <SelectContent>
                    {providers.map((p) => (
                      <SelectItem key={p.id} value={p.id}>
                        {p.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
          </div>
        ) : null}
        <div className="flex flex-col gap-3">
          <div className="flex items-center gap-2">
            <Checkbox
              id="standby-automatic"
              checked={automatic}
              onCheckedChange={(on) => setAutomatic(on === true)}
            />
            <Label htmlFor="standby-automatic">{t(m("cluster.standby.automatic"))}</Label>
          </div>
          {automatic ? (
            <Field
              label={t(m("cluster.standby.after"))}
              description={t(m("cluster.standby.afterHelp"))}
              className="max-w-xs"
            >
              <Input
                type="number"
                min={2}
                max={1440}
                value={after}
                onChange={(e) => setAfter(e.target.value)}
              />
            </Field>
          ) : null}
        </div>
        {destinations.length > 0 ? (
          <Field
            label={t(m("cluster.standby.destination"))}
            description={t(m("cluster.standby.destinationHelp"))}
            className="max-w-md"
          >
            {(control) => (
              <Select value={destination} onValueChange={setDestination}>
                <SelectTrigger {...control}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={noDestination}>
                    {t(m("cluster.standby.noDestination"))}
                  </SelectItem>
                  {destinations.map((d) => (
                    <SelectItem key={d.id} value={d.id}>
                      {d.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
        ) : null}
        <div>
          <Button type="submit" disabled={!ready}>
            {t(m("cluster.standby.submit"))}
          </Button>
        </div>
      </Form>
      {change.dialog}
    </>
  );
}
