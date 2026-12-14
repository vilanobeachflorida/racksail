import { Link } from "@tanstack/react-router";
import { ArrowLeft } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { type AddServerBody, addServer, type JoinTicket, type Role, roles } from "../api";
import { m } from "../m";
import { ClusterScreen, TicketView, useChange } from "../parts";

const namePattern = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** Reads labels written one per line as name=value. */
export function parseLabels(text: string): Record<string, string> | null {
  const out: Record<string, string> = {};
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (line === "") {
      continue;
    }
    const at = line.indexOf("=");
    if (at <= 0) {
      return null;
    }
    out[line.slice(0, at).trim()] = line.slice(at + 1).trim();
  }
  return out;
}

/** Adds a server to the cluster and shows the command that joins it, once. */
function AddServer() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const change = useChange();
  const [name, setName] = useState("");
  const [address, setAddress] = useState("");
  const [chosen, setChosen] = useState<Role[]>(["web"]);
  const [labels, setLabels] = useState("");
  const [maxAccounts, setMaxAccounts] = useState("");
  const [hours, setHours] = useState("24");
  const [ticket, setTicket] = useState<JoinTicket | null>(null);
  const nameBad = name !== "" && !namePattern.test(name);
  const parsedLabels = parseLabels(labels);
  // Shown as they're typed, and hold the form back meanwhile.
  const nameProblem = nameBad ? t(m("cluster.add.nameBad")) : undefined;
  const labelsProblem = parsedLabels === null ? t(m("cluster.add.labelsBad")) : undefined;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!namePattern.test(name) || parsedLabels === null) {
      return;
    }
    const body: AddServerBody = {
      name,
      ...(address.trim() ? { address: address.trim() } : {}),
      roles: chosen,
      ...(Object.keys(parsedLabels).length ? { labels: parsedLabels } : {}),
      ...(Number(maxAccounts) > 0 ? { maxAccounts: Number(maxAccounts) } : {}),
      ...(Number(hours) > 0 ? { hours: Number(hours) } : {}),
    };
    change.start(t(m("cluster.add.changeTitle"), { name }), t(m("cluster.add.changeHelp")), {
      send: async (options) => {
        const out = await addServer(api, body, options.dryRun === true);
        if (!options.dryRun) {
          setTicket(out);
        }
        return out.changeSet as unknown as ChangeSet;
      },
      // The token is made anew for each request, so applying sends it
      // again rather than the preview.
      carriesSecrets: true,
    });
  };

  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div>
        <Button asChild variant="ghost" size="sm">
          <Link activeOptions={{ exact: true }} to="/cluster/servers">
            <ArrowLeft aria-hidden="true" />
            {t(m("cluster.servers.title"))}
          </Link>
        </Button>
      </div>
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{t(m("cluster.add.title"))}</h1>
        <p className="text-muted-foreground text-sm">{t(m("cluster.add.intro"))}</p>
      </header>
      {ticket ? (
        <div className="flex flex-col gap-4">
          <TicketView ticket={ticket} />
          <div className="flex gap-3">
            {ticket.server ? (
              <Button asChild>
                <Link to={`/cluster/servers/${encodeURIComponent(ticket.server)}`}>
                  {t(m("cluster.add.open"))}
                </Link>
              </Button>
            ) : null}
            <Button asChild variant="outline">
              <Link to="/cluster/servers">{t(m("cluster.add.done"))}</Link>
            </Button>
          </div>
        </div>
      ) : (
        <Card>
          <CardContent className="pt-6">
            <Form className="flex flex-col gap-5" onSubmit={submit}>
              <Field
                label={t(m("cluster.add.name"))}
                description={t(m("cluster.add.nameHelp"))}
                error={nameProblem}
                check={nameProblem}
                required
              >
                <Input
                  value={name}
                  onChange={(e) => setName(e.target.value.toLowerCase())}
                  autoComplete="off"
                  required
                />
              </Field>
              <Field
                label={t(m("cluster.add.address"))}
                description={t(m("cluster.add.addressHelp"))}
              >
                <Input
                  value={address}
                  onChange={(e) => setAddress(e.target.value)}
                  inputMode="decimal"
                />
              </Field>
              <fieldset className="flex flex-col gap-2">
                <legend className="mb-1 font-medium text-sm">{t(m("cluster.add.roles"))}</legend>
                <p className="text-muted-foreground text-xs">{t(m("cluster.add.rolesHelp"))}</p>
                <div className="flex flex-wrap gap-4">
                  {roles.map((r) => (
                    <div key={r} className="flex items-center gap-2">
                      <Checkbox
                        id={`role-${r}`}
                        checked={chosen.includes(r)}
                        onCheckedChange={(on) =>
                          setChosen((now) => (on ? [...now, r] : now.filter((x) => x !== r)))
                        }
                      />
                      <Label htmlFor={`role-${r}`}>{t(m(`cluster.role.${r}`))}</Label>
                    </div>
                  ))}
                </div>
              </fieldset>
              <Field
                label={t(m("cluster.add.labels"))}
                description={t(m("cluster.add.labelsHelp"))}
                error={labelsProblem}
                check={labelsProblem}
              >
                <Textarea value={labels} onChange={(e) => setLabels(e.target.value)} rows={3} />
              </Field>
              <div className="grid gap-5 sm:grid-cols-2">
                <Field
                  label={t(m("cluster.add.maxAccounts"))}
                  description={t(m("cluster.add.maxAccountsHelp"))}
                >
                  <Input
                    type="number"
                    min={0}
                    value={maxAccounts}
                    onChange={(e) => setMaxAccounts(e.target.value)}
                  />
                </Field>
                <Field
                  label={t(m("cluster.add.hours"))}
                  description={t(m("cluster.add.hoursHelp"))}
                >
                  <Input
                    type="number"
                    min={1}
                    max={168}
                    value={hours}
                    onChange={(e) => setHours(e.target.value)}
                  />
                </Field>
              </div>
              <div>
                <Button type="submit">{t(m("cluster.add.submit"))}</Button>
              </div>
            </Form>
          </CardContent>
        </Card>
      )}
      {change.dialog}
    </div>
  );
}

/** /cluster/servers/new: adds a server and shows how to join it. */
export default function AddServerScreen() {
  return <ClusterScreen>{() => <AddServer />}</ClusterScreen>;
}
