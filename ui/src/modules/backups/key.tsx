import { useQueryClient } from "@tanstack/react-query";
import { Copy, KeyRound, ShieldCheck } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { useStepUp } from "@/app/identity/step-up";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  base,
  beginCeremony,
  type Ceremony,
  confirmCeremony,
  list,
  useDestinations,
  useKeyState,
} from "./api";
import { m } from "./ids";
import { BackupsScreen, Fact, Facts, Gate, ScreenHeader, useBackupsChange } from "./parts";

/** The key, shown this once, in its groups, with what to do with it. */
function ShownKey({ ceremony, onSaved }: { ceremony: Ceremony; onSaved: () => void }) {
  const intl = useIntl();
  const f = useFormat();
  const [saved, setSaved] = useState(false);
  const groups = ceremony.key.split("-");
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("backups.key.shownTitle"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m("backups.key.shownHelp"), {
            time: f.time(new Date(ceremony.expires)),
          })}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <p
          className="grid grid-cols-4 gap-2 rounded-lg border border-border bg-muted p-4 text-center font-mono text-lg tracking-wider sm:grid-cols-8"
          translate="no"
        >
          <span className="sr-only">{intl.formatMessage(m("backups.key.theKey"))}</span>
          {groups.map((g, i) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: groups can repeat, so their place tells them apart
            <span key={i}>{g}</span>
          ))}
        </p>
        <div className="flex flex-wrap items-center gap-3">
          <Button
            type="button"
            variant="outline"
            onClick={() =>
              void navigator.clipboard
                .writeText(ceremony.key)
                .then(() => toast.success(intl.formatMessage(m("backups.key.copied"))))
            }
          >
            <Copy aria-hidden="true" />
            {intl.formatMessage(m("backups.key.copy"))}
          </Button>
          <span className="text-muted-foreground text-sm">
            {intl.formatMessage(m("backups.key.fingerprint"), {
              fingerprint: ceremony.fingerprint,
            })}
          </span>
        </div>
        <Alert tone="warning" title={intl.formatMessage(m("backups.key.whereTitle"))}>
          {intl.formatMessage(m("backups.key.where"))}
        </Alert>
        <div className="flex items-center gap-3">
          <Checkbox
            id="key-saved"
            checked={saved}
            onCheckedChange={(on) => setSaved(on === true)}
          />
          <Label htmlFor="key-saved">{intl.formatMessage(m("backups.key.saved"))}</Label>
        </div>
        <div>
          <Button disabled={!saved} onClick={onSaved}>
            {intl.formatMessage(m("backups.key.next"))}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

/** Asks for the key back, as it was saved, and keeps it once it matches. */
function TypeBack({ ceremony, onKept }: { ceremony: Ceremony; onKept: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const change = useBackupsChange();
  const [typed, setTyped] = useState("");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    change.launch({
      title: intl.formatMessage(
        ceremony.replaces ? m("backups.key.replaceTitle") : m("backups.key.keepTitle"),
        { fingerprint: ceremony.fingerprint, old: ceremony.replaces ?? "" },
      ),
      description: intl.formatMessage(
        ceremony.replaces ? m("backups.key.replaceHelp") : m("backups.key.keepHelp"),
      ),
      // The key is the change's secret, which a preview doesn't keep.
      carriesSecrets: true,
      send: (options) => confirmCeremony(api, ceremony.ceremony, typed, options),
      onApplied: onKept,
    });
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("backups.key.typeTitle"))}</CardTitle>
        <CardDescription>{intl.formatMessage(m("backups.key.typeHelp"))}</CardDescription>
      </CardHeader>
      <CardContent>
        <Form className="flex flex-col gap-4" onSubmit={submit}>
          <Field label={intl.formatMessage(m("backups.key.theKey"))}>
            <Input
              value={typed}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              onChange={(e) => setTyped(e.target.value)}
            />
          </Field>
          <div>
            <Button type="submit" disabled={typed.trim() === ""}>
              <ShieldCheck aria-hidden="true" />
              {intl.formatMessage(m("backups.key.keep"))}
            </Button>
          </div>
        </Form>
        {change.dialog}
      </CardContent>
    </Card>
  );
}

function KeyScreen() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const { guard } = useStepUp();
  const state = useKeyState();
  const destinations = useDestinations();
  const [ceremony, setCeremony] = useState<Ceremony | null>(null);
  const [step, setStep] = useState<"show" | "type">("show");
  const [busy, setBusy] = useState(false);
  const names = new Map(destinations.items.map((d) => [d.id, d.spec.name]));
  const key = state.data;
  const begin = async () => {
    setBusy(true);
    try {
      const shown = await guard(() => beginCeremony(api));
      setCeremony(shown);
      setStep("show");
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Gate
      pending={state.isPending}
      error={state.error}
      failed={intl.formatMessage(m("backups.key.failed"))}
      onRetry={() => void state.refetch()}
    >
      <div className="mx-auto flex max-w-4xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.key.title"))}
          description={intl.formatMessage(m("backups.key.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
          badges={key?.exists ? <Badge variant="outline">{key.fingerprint}</Badge> : null}
        />
        {ceremony ? (
          step === "show" ? (
            <ShownKey ceremony={ceremony} onSaved={() => setStep("type")} />
          ) : (
            <TypeBack
              ceremony={ceremony}
              onKept={() => {
                setCeremony(null);
                void queryClient.invalidateQueries({ queryKey: ["backups", "key"] });
                toast.success(intl.formatMessage(m("backups.key.kept")));
              }}
            />
          )
        ) : (
          <>
            {key?.exists ? (
              <>
                {key.rotationDue ? (
                  <Alert
                    tone="info"
                    title={intl.formatMessage(m("backups.key.dueTitle"), {
                      days: key.ageDays ?? 0,
                    })}
                  >
                    {intl.formatMessage(m("backups.key.dueHelp"))}
                  </Alert>
                ) : null}
                {key.replacing ? (
                  <Alert tone="info" title={intl.formatMessage(m("backups.key.moving"))}>
                    {intl.formatMessage(m("backups.key.movingHelp"), {
                      destinations: intl.formatList(
                        list(key.pending).map((d) => {
                          const name = names.get(d) ?? d;
                          // Which saved key each still needs, as one away
                          // through two ceremonies opens with an older one.
                          const fingerprint = key.pendingKeys?.[d];
                          return fingerprint
                            ? intl.formatMessage(m("backups.key.pendingOn"), {
                                destination: name,
                                fingerprint,
                              })
                            : name;
                        }),
                      ),
                    })}
                  </Alert>
                ) : null}
                <Facts label={intl.formatMessage(m("backups.key.title"))}>
                  <Fact label={intl.formatMessage(m("backups.key.fingerprintLabel"))}>
                    {key.fingerprint}
                  </Fact>
                  <Fact label={intl.formatMessage(m("backups.key.confirmed"))}>
                    {key.confirmed ? f.date(new Date(key.confirmed)) : f.none}
                  </Fact>
                  <Fact label={intl.formatMessage(m("backups.key.age"))}>
                    {intl.formatMessage(m("backups.key.days"), { days: key.ageDays ?? 0 })}
                  </Fact>
                  <Fact label={intl.formatMessage(m("backups.key.opens"))}>
                    {f.number(list(key.destinations).length)}
                  </Fact>
                </Facts>
              </>
            ) : (
              <Card>
                <CardHeader>
                  <CardTitle>{intl.formatMessage(m("backups.key.whatTitle"))}</CardTitle>
                </CardHeader>
                <CardContent className="flex flex-col gap-2 text-sm">
                  <p>{intl.formatMessage(m("backups.key.what1"))}</p>
                  <p>{intl.formatMessage(m("backups.key.what2"))}</p>
                  <p>{intl.formatMessage(m("backups.key.what3"))}</p>
                </CardContent>
              </Card>
            )}
            {allowed("backups.destination.key") ? (
              <div className="flex flex-col items-start gap-2">
                <Button busy={busy} onClick={() => void begin()}>
                  <KeyRound aria-hidden="true" />
                  {intl.formatMessage(key?.exists ? m("backups.key.new") : m("backups.key.make"))}
                </Button>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(
                    key?.exists ? m("backups.key.newHelp") : m("backups.key.makeHelp"),
                  )}
                </p>
              </div>
            ) : null}
          </>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsKey() {
  return (
    <BackupsScreen>
      <KeyScreen />
    </BackupsScreen>
  );
}
