import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, KeyRound } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { kindNames, useKind } from "@/modules/backups/api";
import { BackupsMessages } from "@/modules/backups/catalog";
import {
  type DestinationDraft,
  DestinationFields,
  destinationProblems,
  draftProblem,
  draftSecrets,
  draftSpec,
  emptyDraft,
  problemsAfter,
} from "@/modules/backups/destination-fields";
import { m as backupsMessage } from "@/modules/backups/ids";
import { useStepUp } from "../identity/step-up";
import { isOn, useModuleStates } from "../modules";
import { createResource } from "../screens/resources/api";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Ceremony = Schemas["BackupsCeremony"];

/**
 * The first destination, described as the backups screens describe one:
 * the chosen type's fields alone, in the order people fill them in, with
 * what the panel finds wrong under each.
 */
function DestinationForm() {
  const intl = useIntl();
  const api = useApi();
  const kind = useKind(kindNames.destination).kind;
  const flow = useChangeFlow();
  const [name, setName] = useState("");
  const [draft, setDraft] = useState<DestinationDraft>(emptyDraft);
  const [problems, setProblems] = useState<Record<string, string>>({});
  const blocked = draftProblem(draft);
  const { name: nameProblem, ...fieldProblems } = problems;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || blocked) {
      return;
    }
    const spec = draftSpec(name.trim(), draft);
    const secrets = draftSecrets(draft);
    const carriesSecrets = Object.keys(secrets).length > 0;
    setProblems({});
    void flow.preview(
      async (dryRun) => {
        try {
          return await createResource(
            api,
            kind,
            { spec, scope: { level: "server" }, ...(carriesSecrets ? { secrets } : {}) },
            { dryRun },
          );
        } catch (error) {
          // The fields show what is wrong with them; the flow says the rest.
          setProblems(destinationProblems(intl, error));
          throw error;
        }
      },
      { resend: carriesSecrets },
    );
  };
  return (
    <>
      <Form className="flex flex-col gap-4" onSubmit={submit}>
        <Field
          label={intl.formatMessage(backupsMessage("backups.dest.name"))}
          description={intl.formatMessage(backupsMessage("backups.form.nameHelp"))}
          error={nameProblem}
        >
          <Input
            value={name}
            required
            pattern="[a-z][a-z0-9\-]{0,39}"
            placeholder={intl.formatMessage(backupsMessage("backups.dest.namePlaceholder"))}
            onChange={(e) => {
              setName(e.target.value.toLowerCase());
              setProblems((current) =>
                Object.fromEntries(Object.entries(current).filter(([path]) => path !== "name")),
              );
            }}
          />
        </Field>
        <DestinationFields
          draft={draft}
          problems={fieldProblems}
          onChange={(next) => {
            setProblems((current) => problemsAfter(current, draft, next));
            setDraft(next);
          }}
        />
        <div>
          <Button
            type="submit"
            aria-haspopup="dialog"
            busy={flow.busy}
            disabled={!kind || name.trim() === "" || blocked !== null}
          >
            {intl.formatMessage(m.backupsAddDestination)}
          </Button>
        </div>
      </Form>
      <ChangeDialog flow={flow} />
    </>
  );
}

/** Where backups go, in the words of the backups screens, which load with it. */
function Destination() {
  return (
    <BackupsMessages fallback={<Skeleton className="h-48 w-full" />}>
      <DestinationForm />
    </BackupsMessages>
  );
}

/**
 * The key ceremony: a new backup key shown once, to write down away from
 * the server, then typed back so nobody keeps a key they never saved.
 */
function KeyCeremony() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const { guard } = useStepUp();
  const [ceremony, setCeremony] = useState<Ceremony | null>(null);
  const [saved, setSaved] = useState(false);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const flow = useChangeFlow({
    onApplied: () => {
      setCeremony(null);
      void queryClient.invalidateQueries({ queryKey: ["setup", "backup-key"] });
    },
  });
  const begin = async () => {
    setBusy(true);
    try {
      setCeremony(await guard(() => unwrap(api.POST("/api/v1/backups/key/ceremony"))));
      setSaved(false);
      setTyped("");
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  if (!ceremony) {
    return (
      <div className="flex flex-col items-start gap-2">
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m.backupsKeyHelp)}</p>
        <Button busy={busy} onClick={() => void begin()}>
          <KeyRound aria-hidden="true" />
          {intl.formatMessage(m.backupsKeyBegin)}
        </Button>
      </div>
    );
  }
  if (!saved) {
    return (
      <div className="flex flex-col gap-3">
        <Alert tone="warning" title={intl.formatMessage(m.backupsKeyShown)}>
          {intl.formatMessage(m.backupsKeyShownHelp)}
        </Alert>
        <code className="break-all rounded-md border bg-muted p-3 font-mono text-sm">
          {ceremony.key}
        </code>
        <div className="flex flex-wrap gap-2">
          <Button
            variant="outline"
            onClick={() =>
              void navigator.clipboard
                ?.writeText(ceremony.key)
                .then(() => toast.success(intl.formatMessage(m.backupsKeyCopied)))
                .catch(() => {})
            }
          >
            <Copy aria-hidden="true" />
            {intl.formatMessage(m.backupsKeyCopy)}
          </Button>
          <Button onClick={() => setSaved(true)}>{intl.formatMessage(m.backupsKeySaved)}</Button>
        </div>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <Field
        label={intl.formatMessage(m.backupsKeyType)}
        description={intl.formatMessage(m.backupsKeyTypeHelp)}
      >
        <Input
          value={typed}
          onChange={(e) => setTyped(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          className="font-mono"
        />
      </Field>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" onClick={() => setSaved(false)}>
          {intl.formatMessage(m.backupsKeyShowAgain)}
        </Button>
        <Button
          aria-haspopup="dialog"
          disabled={typed.trim() === ""}
          busy={flow.busy}
          onClick={() =>
            void flow.preview(
              (dryRun) =>
                unwrap(
                  api.POST("/api/v1/backups/key/ceremony/{ceremony}/confirm", {
                    params: { path: { ceremony: ceremony.ceremony }, query: { dryRun } },
                    body: { key: typed },
                  }),
                ),
              { resend: true },
            )
          }
        >
          {intl.formatMessage(m.backupsKeyKeep)}
        </Button>
      </div>
      <ChangeDialog flow={flow} />
    </div>
  );
}

/**
 * Backups: the module on, a first destination, and the backup key, which
 * restoring a server whose panel is gone needs.
 */
export default function BackupsStep({ onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  const states = useModuleStates();
  const on = isOn(states, "backups");
  const turnOn = useChangeFlow();
  const destinations = useQuery({
    queryKey: ["setup", "backup-destinations"],
    queryFn: () => unwrap(api.GET("/api/v1/backups/destinations")),
    enabled: on,
  });
  const key = useQuery({
    queryKey: ["setup", "backup-key"],
    queryFn: () => unwrap(api.GET("/api/v1/backups/key")),
    enabled: on,
  });
  if (!on) {
    return (
      <div className="flex flex-col items-start gap-2">
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m.backupsOff)}</p>
        <Button
          busy={turnOn.busy}
          onClick={() =>
            void turnOn.preview((dryRun) =>
              unwrap(
                api.POST("/api/v1/modules/{id}/actions/turn_on", {
                  params: { path: { id: "backups" }, query: { dryRun } },
                }),
              ),
            )
          }
        >
          {intl.formatMessage(m.backupsTurnOn)}
        </Button>
        <ChangeDialog flow={turnOn} />
      </div>
    );
  }
  if (destinations.isPending || key.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  const first = destinations.data?.items?.[0];
  const hasKey = key.data?.exists === true;
  // The panel only takes a destination once there is a key to encrypt
  // backups with, so the key comes first.
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-3" aria-labelledby="setup-key">
        <h3 id="setup-key" className="font-medium">
          {intl.formatMessage(m.backupsKey)}
        </h3>
        {hasKey ? (
          <p className="text-sm">
            {intl.formatMessage(m.backupsKeySet, { fingerprint: key.data?.fingerprint ?? "" })}
          </p>
        ) : (
          <KeyCeremony />
        )}
      </section>
      <section className="flex flex-col gap-3" aria-labelledby="setup-destination">
        <h3 id="setup-destination" className="font-medium">
          {intl.formatMessage(m.backupsDestination)}
        </h3>
        {first ? (
          <p className="text-sm">
            {intl.formatMessage(m.backupsDestinationSet, { name: first.spec.name })}
          </p>
        ) : (
          <>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m.backupsDestinationHelp)}
            </p>
            {hasKey ? (
              <Destination />
            ) : (
              <p className="text-sm">{intl.formatMessage(m.backupsDestinationAfterKey)}</p>
            )}
          </>
        )}
      </section>
      <div>
        <Button disabled={!first || !hasKey} onClick={onDone}>
          {intl.formatMessage(m.continue)}
        </Button>
      </div>
    </div>
  );
}
