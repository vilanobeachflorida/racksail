import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Form } from "@/design/components/ui/form";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { isOn, useModuleStates } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { useResourceUpdates } from "../settings/live";
import { type PoolChoice, type Stick, stickKey, useStickPools } from "./api";
import { emptyLogin, LoginFields, loginGiven, useSaveLogin } from "./login";
import { m } from "./messages";
import { PoolPicker, TurnOn } from "./pools";
import { RestoreCopy } from "./restore";
import { type Restart, Waiting } from "./waiting";

/** The pools, once the storage module is on, which makes them and takes them in. */
function usePools() {
  const on = isOn(useModuleStates(), "storage");
  const pools = useStickPools(on);
  return { on, pools };
}

/** Reads the pools again when one is made or taken in, or changes. */
function PoolUpdates() {
  useResourceUpdates(["storage.pool"], [[...stickKey, "pools"]]);
  return null;
}

const storageOff = (
  <TurnOn module="storage" why={m("stick.storageOff")} label={m("stick.storageTurnOn")} />
);

/** What's worth knowing of the pool someone chose, before anything moves there. */
function PoolNotes({ pool }: { pool: PoolChoice }) {
  const intl = useIntl();
  return (
    <>
      {pool.rotational ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("stick.poolHardDisksTitle"), { pool: pool.name })}
        >
          {intl.formatMessage(m("stick.poolHardDisksHelp"))}
        </Alert>
      ) : null}
      {pool.readOnly ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m("stick.poolReadOnlyTitle"), { pool: pool.name })}
        >
          {intl.formatMessage(m("stick.poolReadOnlyHelp"))}
        </Alert>
      ) : null}
    </>
  );
}

/**
 * Moves the server's own data to a pool, the first one or another. A new
 * server gets the login of its administrator on the way, since only a
 * server with a place for its data keeps one.
 */
export function MoveData({
  stick,
  onRestart,
}: {
  stick: Stick;
  onRestart: (restart: Restart) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const saveLogin = useSaveLogin();
  const { on, pools } = usePools();
  const [chosenId, setChosenId] = useState("");
  const [instead, setInstead] = useState(false);
  const [login, setLogin] = useState(emptyLogin);
  const [saving, setSaving] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const chosen = pools.data?.find((p) => p.id === chosenId);
  const flow = useChangeFlow({
    restarts: true,
    onApplied: (applied) =>
      onRestart({ for: "move", pool: chosen?.name ?? "", job: applied?.job || undefined }),
  });
  const askLogin = stick.status?.data === "memory" && !stick.status.admin;
  if (!on) {
    return storageOff;
  }
  const other = chosen?.server;
  const ready = chosen !== undefined && (!other || instead);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!chosen || !ready) {
      return;
    }
    if (askLogin && loginGiven(login)) {
      setSaving(true);
      setProblem(null);
      try {
        await saveLogin(login);
      } catch (error) {
        setProblem(errorMessage(intl, error));
        return;
      } finally {
        setSaving(false);
      }
    }
    void flow.preview((dryRun) =>
      unwrap(
        api.POST("/api/v1/core/usb-stick/{id}/actions/use_pool", {
          params: { path: { id: stick.id }, query: { dryRun } },
          body: { pool: chosen.id, ...(other ? { instead } : {}) },
        }),
      ),
    );
  };
  return (
    <>
      <PoolUpdates />
      <Form className="flex flex-col gap-6" onSubmit={(e) => void submit(e)}>
        <PoolPicker
          pools={pools}
          use="place"
          chosen={chosenId}
          onChoose={(next) => {
            setChosenId(next);
            setInstead(false);
          }}
        />
        {chosen ? <PoolNotes pool={chosen} /> : null}
        {other ? (
          <div className="flex items-start gap-2">
            <Checkbox
              id={`${id}-instead`}
              checked={instead}
              onCheckedChange={(v) => setInstead(v === true)}
              aria-describedby={`${id}-instead-help`}
              className="mt-0.5"
            />
            <div className="flex flex-col gap-1">
              <label htmlFor={`${id}-instead`} className="font-medium text-sm">
                {intl.formatMessage(m("stick.poolInstead"), { name: other.name })}
              </label>
              <p id={`${id}-instead-help`} className="text-muted-foreground text-sm">
                {intl.formatMessage(m("stick.poolInsteadHelp"), { name: other.name })}
              </p>
            </div>
          </div>
        ) : null}
        {askLogin && chosen ? (
          <section className="flex flex-col gap-4" aria-labelledby={`${id}-login`}>
            <div className="flex flex-col gap-1">
              <h3 id={`${id}-login`} className="font-medium">
                {intl.formatMessage(m("stick.login"))}
              </h3>
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("stick.loginFirstHelp"))}
              </p>
            </div>
            <LoginFields draft={login} onChange={setLogin} />
          </section>
        ) : null}
        {problem ? (
          <Alert tone="danger" title={intl.formatMessage(m("stick.loginFailed"))}>
            {problem}
          </Alert>
        ) : null}
        {chosen ? (
          <div>
            <Button
              type="submit"
              aria-haspopup="dialog"
              busy={saving || flow.busy}
              disabled={!ready}
            >
              {intl.formatMessage(m("stick.move"), { pool: chosen.name })}
            </Button>
          </div>
        ) : null}
      </Form>
      <ChangeDialog flow={flow} />
    </>
  );
}

/** Brings the server back whose data is on a pool. */
function BringBack({ stick, onRestart }: { stick: Stick; onRestart: (restart: Restart) => void }) {
  const intl = useIntl();
  const api = useApi();
  const { on, pools } = usePools();
  const [chosenId, setChosenId] = useState("");
  const chosen = pools.data?.find((p) => p.id === chosenId);
  const name = chosen?.server?.name ?? "";
  const flow = useChangeFlow({
    restarts: true,
    onApplied: (applied) => onRestart({ for: "back", name, job: applied?.job || undefined }),
  });
  if (!on) {
    return storageOff;
  }
  return (
    <div className="flex flex-col gap-6">
      <PoolUpdates />
      <PoolPicker pools={pools} use="back" chosen={chosenId} onChoose={setChosenId} />
      {chosen ? (
        <div>
          <Button
            aria-haspopup="dialog"
            busy={flow.busy}
            onClick={() =>
              void flow.preview((dryRun) =>
                unwrap(
                  api.POST("/api/v1/core/usb-stick/{id}/actions/bring_back", {
                    params: { path: { id: stick.id }, query: { dryRun } },
                    body: { pool: chosen.id },
                  }),
                ),
              )
            }
          >
            {intl.formatMessage(m("stick.bringBack"), { name })}
          </Button>
        </div>
      ) : null}
      <ChangeDialog flow={flow} />
    </div>
  );
}

const uses = [
  { value: "new", title: m("stick.useNew"), help: m("stick.useNewHelp") },
  { value: "back", title: m("stick.useBack"), help: m("stick.useBackHelp") },
  { value: "copy", title: m("stick.useCopy"), help: m("stick.useCopyHelp") },
] as const;

type Use = (typeof uses)[number]["value"];

/**
 * Where a server that keeps nothing yet gets its data from, and where it
 * puts it: a new one chooses a pool, and one that ran before comes back
 * from its pool, or from a copy of its panel's settings and then chooses
 * one. All of them restart the server or its panel, which this waits for
 * before it goes on at the given path.
 */
export function FirstData({ stick, to }: { stick: Stick; to: string }) {
  const intl = useIntl();
  const id = useId();
  const [use, setUse] = useState<Use>("new");
  const [restart, setRestart] = useState<Restart | null>(null);
  if (restart) {
    return <Waiting restart={restart} to={to} onAgain={() => setRestart(null)} />;
  }
  const moveFailed = stick.status?.moveProblem ? (
    <Alert tone="danger" title={intl.formatMessage(m("stick.moveFailed"))}>
      {stick.status.moveProblem}
    </Alert>
  ) : null;
  // With its settings back, only the place for its data is left to choose.
  if (stick.status?.restored) {
    return (
      <div className="flex flex-col gap-6">
        {moveFailed}
        <Alert tone="success" title={intl.formatMessage(m("stick.restored"))}>
          {intl.formatMessage(m("stick.restoredHelp"))}
        </Alert>
        <MoveData stick={stick} onRestart={setRestart} />
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-6">
      {moveFailed}
      <RadioGroup
        value={use}
        onValueChange={(v) => setUse(v as Use)}
        aria-label={intl.formatMessage(m("stick.use"))}
        className="gap-3"
      >
        {uses.map((u) => (
          <label
            key={u.value}
            htmlFor={`${id}-${u.value}`}
            className="flex cursor-pointer gap-3 rounded-lg border p-3 has-[[data-state=checked]]:border-primary"
          >
            <RadioGroupItem id={`${id}-${u.value}`} value={u.value} className="mt-1" />
            <span className="flex flex-col gap-1">
              <span className="font-medium">{intl.formatMessage(u.title)}</span>
              <span className="text-muted-foreground text-sm">{intl.formatMessage(u.help)}</span>
            </span>
          </label>
        ))}
      </RadioGroup>
      {use === "new" ? (
        <MoveData stick={stick} onRestart={setRestart} />
      ) : use === "back" ? (
        <BringBack stick={stick} onRestart={setRestart} />
      ) : (
        <RestoreCopy onRestart={setRestart} />
      )}
    </div>
  );
}
