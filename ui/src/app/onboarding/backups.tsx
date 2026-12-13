import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, KeyRound } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { ApiError, type Schemas, unwrap } from "@/lib/api/client";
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

/** Whether everything the panel found wrong is with fields the destination's form shows. */
function onlyFields(error: unknown): boolean {
  const problems = error instanceof ApiError ? (error.problem.errors ?? []) : [];
  return (
    problems.length > 0 &&
    problems.every((p) => /^(?:body\.)?(?:spec|secrets)\./.test(p.location ?? ""))
  );
}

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
      (dryRun) =>
        createResource(
          api,
          kind,
          { spec, scope: { level: "server" }, ...(carriesSecrets ? { secrets } : {}) },
          { dryRun },
        ),
      {
        resend: carriesSecrets,
        // The fields show what is wrong with them; the flow says the rest.
        showProblem: (error) => {
          setProblems(destinationProblems(intl, error));
          return onlyFields(error);
        },
      },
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

/** The steps of the key ceremony, each of which takes the place of the one before. */
type CeremonyStep = "begin" | "shown" | "typed";

/**
 * The key ceremony: a new backup key shown once, to write down away from
 * the server, then typed back so nobody keeps a key they never saved.
 */
function KeyCeremony() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const { guard } = useStepUp();
  const id = useId();
  const [ceremony, setCeremony] = useState<Ceremony | null>(null);
  const [saved, setSaved] = useState(false);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  // Why the ceremony is back at its start: the key couldn't be made, or
  // it was shown too long ago to keep.
  const [problem, setProblem] = useState<string | null>(null);
  // The panel's reason for not taking the key typed back.
  const [mismatch, setMismatch] = useState<string | null>(null);
  // Each step takes the place of the one before, the button just pressed
  // with it, so what the next one asks of the person takes focus, once it
  // can: a button that's busy can't take it yet.
  const [focus, setFocus] = useState<CeremonyStep | null>(null);
  const beginButton = useRef<HTMLButtonElement>(null);
  const shownKey = useRef<HTMLFieldSetElement>(null);
  const typedKey = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const target = focus && { begin: beginButton, shown: shownKey, typed: typedKey }[focus].current;
    if (target && !target.matches(":disabled")) {
      target.focus();
      setFocus(null);
    }
  });
  const flow = useChangeFlow({
    onApplied: () => {
      setCeremony(null);
      void queryClient.invalidateQueries({ queryKey: ["setup", "backup-key"] });
    },
  });
  const begin = async () => {
    setBusy(true);
    setProblem(null);
    try {
      setCeremony(await guard(() => unwrap(api.POST("/api/v1/backups/key/ceremony"))));
      setSaved(false);
      setTyped("");
      setMismatch(null);
      setFocus("shown");
    } catch (error) {
      setProblem(errorMessage(intl, error));
      setFocus("begin");
    } finally {
      setBusy(false);
    }
  };
  const keep = (shown: Ceremony) =>
    void flow.preview(
      (dryRun) =>
        unwrap(
          api.POST("/api/v1/backups/key/ceremony/{ceremony}/confirm", {
            params: { path: { ceremony: shown.ceremony }, query: { dryRun } },
            body: { key: typed },
          }),
        ),
      {
        resend: true,
        showProblem: (error) => {
          if (!(error instanceof ApiError)) {
            return false;
          }
          if (error.code === "backups.ceremony_mismatch") {
            setMismatch(errorMessage(intl, error));
            setFocus("typed");
            return true;
          }
          // The key can't be kept any more: a new one starts again.
          if (error.code === "backups.ceremony_gone") {
            setCeremony(null);
            setProblem(errorMessage(intl, error));
            setFocus("begin");
            return true;
          }
          return false;
        },
      },
    );
  let step: ReactNode;
  if (!ceremony) {
    step = (
      <div className="flex flex-col items-start gap-2">
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m.backupsKeyHelp)}</p>
        {problem ? <Alert tone="danger">{problem}</Alert> : null}
        <Button ref={beginButton} busy={busy} onClick={() => void begin()}>
          <KeyRound aria-hidden="true" />
          {intl.formatMessage(m.backupsKeyBegin)}
        </Button>
      </div>
    );
  } else if (!saved) {
    // Screen readers hear the warning and the key itself as it takes focus.
    step = (
      <fieldset
        ref={shownKey}
        tabIndex={-1}
        aria-labelledby={`${id}-shown`}
        aria-describedby={`${id}-shown-help ${id}-key`}
        className="flex min-w-0 flex-col gap-3 rounded-md"
      >
        <Alert
          tone="warning"
          title={<span id={`${id}-shown`}>{intl.formatMessage(m.backupsKeyShown)}</span>}
        >
          <span id={`${id}-shown-help`}>{intl.formatMessage(m.backupsKeyShownHelp)}</span>
        </Alert>
        <code
          id={`${id}-key`}
          translate="no"
          className="break-all rounded-md border bg-muted p-3 font-mono text-sm"
        >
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
          <Button
            onClick={() => {
              setSaved(true);
              setFocus("typed");
            }}
          >
            {intl.formatMessage(m.backupsKeySaved)}
          </Button>
        </div>
      </fieldset>
    );
  } else {
    step = (
      <div className="flex flex-col gap-3">
        <Field
          label={intl.formatMessage(m.backupsKeyType)}
          description={intl.formatMessage(m.backupsKeyTypeHelp)}
          error={mismatch ?? undefined}
        >
          <Input
            ref={typedKey}
            value={typed}
            onChange={(e) => {
              setTyped(e.target.value);
              setMismatch(null);
            }}
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className="font-mono"
          />
        </Field>
        <div className="flex flex-wrap gap-2">
          <Button
            variant="outline"
            onClick={() => {
              setSaved(false);
              setFocus("shown");
            }}
          >
            {intl.formatMessage(m.backupsKeyShowAgain)}
          </Button>
          <Button
            aria-haspopup="dialog"
            disabled={typed.trim() === ""}
            busy={flow.busy}
            onClick={() => keep(ceremony)}
          >
            {intl.formatMessage(m.backupsKeyKeep)}
          </Button>
        </div>
      </div>
    );
  }
  return (
    <>
      {step}
      <ChangeDialog flow={flow} />
    </>
  );
}

/**
 * What takes the place of a part of the step once it's done, such as the
 * key kept, which takes focus then: the part went, with the button that
 * finished it. What's done already when the step opens leaves focus be.
 */
function useFocusOnceDone(done: boolean | undefined) {
  const ref = useRef<HTMLParagraphElement>(null);
  const before = useRef(done);
  useEffect(() => {
    if (done && before.current === false) {
      ref.current?.focus();
    }
    before.current = done;
  }, [done]);
  return ref;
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
  const keptRef = useFocusOnceDone(key.data ? key.data.exists === true : undefined);
  const destinationRef = useFocusOnceDone(
    destinations.data ? (destinations.data.items ?? []).length > 0 : undefined,
  );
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
          <p ref={keptRef} tabIndex={-1} className="text-sm">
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
          <p ref={destinationRef} tabIndex={-1} className="text-sm">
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
