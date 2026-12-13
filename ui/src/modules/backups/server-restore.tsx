import { Link } from "@tanstack/react-router";
import { Search, ServerCog } from "lucide-react";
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
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { EmptyState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  base,
  list,
  listServerBackups,
  restoreServer,
  type ServerBackup,
  type ServerSource,
} from "./api";
import {
  type DestinationDraft,
  DestinationFields,
  draftSecrets,
  draftSpec,
  emptyDraft,
} from "./destination-fields";
import { m } from "./ids";
import { BackupsScreen, Gate, ScreenHeader } from "./parts";

function ServerRestoreScreen() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const { guard } = useStepUp();
  const [draft, setDraft] = useState<DestinationDraft>(emptyDraft);
  const [name, setName] = useState("restore");
  const [key, setKey] = useState("");
  const [source, setSource] = useState<ServerSource | null>(null);
  const [backups, setBackups] = useState<ServerBackup[] | null>(null);
  const [chosen, setChosen] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [started, setStarted] = useState<string | null>(null);
  const find = async (e: FormEvent) => {
    e.preventDefault();
    const src: ServerSource = {
      destination: draftSpec(name.trim() || "restore", draft),
      key: key.trim(),
      ...(Object.keys(draftSecrets(draft)).length > 0 ? { secrets: draftSecrets(draft) } : {}),
    };
    setBusy(true);
    setError(null);
    try {
      const found = await listServerBackups(api, src);
      setSource(src);
      setBackups(list(found.backups));
      setChosen(list(found.backups)[0]?.snapshot ?? "");
    } catch (err) {
      setError(errorMessage(intl, err));
      setBackups(null);
    } finally {
      setBusy(false);
    }
  };
  const restore = async () => {
    if (!source || !chosen) {
      return;
    }
    setBusy(true);
    try {
      await restoreServer(api, source, chosen, true);
      const out = await guard(() => restoreServer(api, source, chosen, false));
      setStarted(out.job ?? "");
      setConfirming(false);
    } catch (err) {
      setError(errorMessage(intl, err));
      setConfirming(false);
    } finally {
      setBusy(false);
    }
  };
  const picked = backups?.find((b) => b.snapshot === chosen);
  // What a person types to confirm restoring another server over this one.
  const confirmWord = intl.formatMessage(m("backups.server.word"));
  return (
    <Gate pending={false} error={null} failed="">
      <div className="mx-auto flex max-w-4xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.server.title"))}
          description={intl.formatMessage(m("backups.server.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
        />
        {!allowed("backups.server.restore") ? (
          <Alert tone="info">{intl.formatMessage(m("backups.server.notAllowed"))}</Alert>
        ) : started !== null ? (
          <Alert tone="success" title={intl.formatMessage(m("backups.server.started"))}>
            <p>{intl.formatMessage(m("backups.server.startedHelp"))}</p>
            {started ? (
              <Link
                to={`/jobs/${started}`}
                className="text-primary underline focus-visible:focus-ring"
              >
                {intl.formatMessage(m("backups.server.follow"))}
              </Link>
            ) : null}
          </Alert>
        ) : (
          <>
            <Alert tone="warning" title={intl.formatMessage(m("backups.server.warningTitle"))}>
              {intl.formatMessage(m("backups.server.warning"))}
            </Alert>
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("backups.server.where"))}</CardTitle>
                <CardDescription>
                  {intl.formatMessage(m("backups.server.whereHelp"))}
                </CardDescription>
              </CardHeader>
              <CardContent>
                <Form className="flex flex-col gap-4" onSubmit={find}>
                  <Field
                    label={intl.formatMessage(m("backups.dest.name"))}
                    description={intl.formatMessage(m("backups.server.nameHelp"))}
                  >
                    <Input value={name} onChange={(e) => setName(e.target.value.toLowerCase())} />
                  </Field>
                  <DestinationFields draft={draft} onChange={setDraft} pools={false} />
                  <Field
                    label={intl.formatMessage(m("backups.key.theKey"))}
                    description={intl.formatMessage(m("backups.server.keyHelp"))}
                  >
                    <Input
                      value={key}
                      required
                      autoComplete="off"
                      spellCheck={false}
                      className="font-mono"
                      onChange={(e) => setKey(e.target.value)}
                    />
                  </Field>
                  <div>
                    <Button
                      type="submit"
                      variant="outline"
                      busy={busy}
                      disabled={key.trim() === ""}
                    >
                      <Search aria-hidden="true" />
                      {intl.formatMessage(m("backups.server.find"))}
                    </Button>
                  </div>
                </Form>
              </CardContent>
            </Card>
            {error ? <Alert tone="danger">{error}</Alert> : null}
            {backups ? (
              backups.length === 0 ? (
                <EmptyState
                  icon={ServerCog}
                  title={intl.formatMessage(m("backups.server.none"))}
                  description={intl.formatMessage(m("backups.server.noneHelp"))}
                />
              ) : (
                <Card>
                  <CardHeader>
                    <CardTitle>{intl.formatMessage(m("backups.server.choose"))}</CardTitle>
                  </CardHeader>
                  <CardContent className="flex flex-col gap-4">
                    <RadioGroup
                      value={chosen}
                      onValueChange={setChosen}
                      aria-label={intl.formatMessage(m("backups.server.choose"))}
                    >
                      {backups.map((b) => (
                        <div
                          key={b.snapshot}
                          className="flex items-start gap-3 rounded-md border border-border p-3"
                        >
                          <RadioGroupItem id={`server-backup-${b.snapshot}`} value={b.snapshot} />
                          <Label
                            htmlFor={`server-backup-${b.snapshot}`}
                            className="flex flex-col items-start gap-0.5"
                          >
                            <span className="tabular-nums">{f.dateTime(new Date(b.time))}</span>
                            <span className="font-normal text-muted-foreground text-xs">
                              {intl.formatMessage(m("backups.server.of"), {
                                host: b.host,
                                id: b.snapshot.slice(0, 8),
                              })}
                            </span>
                          </Label>
                        </div>
                      ))}
                    </RadioGroup>
                    <div>
                      <Button
                        aria-haspopup="dialog"
                        variant="critical"
                        disabled={!picked}
                        onClick={() => setConfirming(true)}
                      >
                        {intl.formatMessage(m("backups.server.restore"))}
                      </Button>
                    </div>
                  </CardContent>
                </Card>
              )
            ) : null}
            <ConfirmDialog
              open={confirming}
              onOpenChange={setConfirming}
              title={intl.formatMessage(m("backups.server.confirmTitle"))}
              description={intl.formatMessage(m("backups.server.confirm"), {
                time: picked ? f.dateTime(new Date(picked.time)) : "",
                host: picked?.host ?? "",
                word: confirmWord,
              })}
              confirmLabel={intl.formatMessage(m("backups.server.restore"))}
              typedConfirmation={confirmWord}
              busy={busy}
              onConfirm={restore}
            />
          </>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsServerRestore() {
  return (
    <BackupsScreen>
      <ServerRestoreScreen />
    </BackupsScreen>
  );
}
