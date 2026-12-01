import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, KeyRound } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { SchemaForm } from "@/design/components/schema-form";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import type { JSONSchema } from "@/lib/schema";
import { useStepUp } from "../identity/step-up";
import { isOn, useModuleStates } from "../modules";
import { createResource } from "../screens/resources/api";
import { formHints, useKindSchemas } from "../screens/resources/kinds";
import { kindFormWords } from "../screens/resources/words";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Ceremony = Schemas["BackupsCeremony"];

/** Where backups go: the first destination, made from its kind's form. */
function Destination() {
  const intl = useIntl();
  const api = useApi();
  const kind = useKindSchemas("backups.destination");
  const flow = useChangeFlow();
  const hints = useMemo(() => (kind.data ? formHints(kind.data) : undefined), [kind.data]);
  if (kind.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (!kind.data?.spec) {
    return null;
  }
  const destinationKind = kind.data;
  return (
    <>
      <SchemaForm
        schema={destinationKind.spec as JSONSchema}
        hints={hints}
        {...kindFormWords(intl, destinationKind.name)}
        submitLabel={intl.formatMessage(m.backupsAddDestination)}
        busy={flow.busy}
        onSubmit={({ spec, secrets }) =>
          void flow.preview(
            (dryRun) => createResource(api, destinationKind, { spec, secrets }, { dryRun }),
            { resend: Object.keys(secrets).length > 0 },
          )
        }
      />
      <ChangeDialog flow={flow} />
    </>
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
