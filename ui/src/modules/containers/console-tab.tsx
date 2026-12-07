import { SquareTerminal, X } from "lucide-react";
import { useCallback, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { useStepUp } from "@/app/identity/step-up";
import { usePermission } from "@/app/modules";
import { Terminal, webSocketTransport } from "@/design/components/terminal";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import type { ResourceContext } from "@/modules/types";
import { execPermission, execURL, workloadOf } from "./api";
import { messages as m } from "./messages";
import type { AppStatus, StackStatus } from "./model";
import { ChoiceField } from "./select-fields";

const shells = ["sh", "bash", "ash"] as const;

/**
 * A shell in a running container of an app or a stack, in the panel's
 * terminal over a WebSocket, which the screens load with the terminal
 * when the tab opens (lazy-tabs.tsx). It opens when asked, after the person
 * confirms it's them when the panel asks for that, since what the shell
 * does is the container's to do.
 */
export default function ConsoleTab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const { session, refresh } = useSession();
  const { confirm } = useStepUp();
  const workload = workloadOf(kind);
  const status = resource.status as (AppStatus & StackStatus) | null;
  const services =
    workload === "stacks"
      ? (status?.services ?? []).filter((s) => s.container?.state === "running").map((s) => s.name)
      : [];
  const running =
    workload === "stacks" ? services.length > 0 : status?.container?.state === "running";
  const [shell, setShell] = useState<(typeof shells)[number]>("sh");
  const [user, setUser] = useState("");
  const [service, setService] = useState("");
  const [opened, setOpened] = useState(0);
  const [declined, setDeclined] = useState(false);
  const chosen = service || services[0] || "";
  const name = String((resource.spec as { name?: string } | null)?.name ?? resource.id);
  const connect = useCallback(
    () =>
      webSocketTransport(
        execURL(workload, resource.id, {
          shell,
          cols: 80,
          rows: 24,
          ...(chosen ? { service: chosen } : {}),
          ...(user.trim() ? { user: user.trim() } : {}),
        }),
      ),
    [workload, resource.id, shell, chosen, user],
  );
  if (!allowed(execPermission)) {
    return <Alert tone="info">{intl.formatMessage(m.consoleNotAllowed)}</Alert>;
  }
  if (!running) {
    return <Alert tone="info">{intl.formatMessage(m.consoleNotRunning)}</Alert>;
  }
  const open = async () => {
    setDeclined(false);
    // A WebSocket can't read why the panel refused it, so the person
    // confirms it's them first when the panel would ask.
    const until = session?.steppedUpUntil ? Date.parse(session.steppedUpUntil) : 0;
    if (session && !session.dev && !session.token && until < Date.now() + 10_000) {
      if (!(await confirm())) {
        setDeclined(true);
        return;
      }
      await refresh();
    }
    setOpened((n) => n + 1);
  };
  if (opened > 0) {
    return (
      <div className="flex flex-col gap-3">
        <Terminal
          key={opened}
          label={intl.formatMessage(m.consoleLabel, { name: chosen || name })}
          connect={connect}
          className="h-[28rem]"
        />
        <Button type="button" variant="outline" className="self-start" onClick={() => setOpened(0)}>
          <X aria-hidden="true" />
          {intl.formatMessage(m.consoleClose)}
        </Button>
      </div>
    );
  }
  return (
    <div className="flex max-w-xl flex-col gap-4">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.consoleHelp)}</p>
      {declined ? <Alert tone="warning">{intl.formatMessage(m.consoleConfirm)}</Alert> : null}
      {services.length > 1 ? (
        <ChoiceField
          label={intl.formatMessage(m.consoleService)}
          value={chosen}
          values={services}
          onChange={setService}
          name={(s) => s}
        />
      ) : null}
      <ChoiceField
        label={intl.formatMessage(m.consoleShell)}
        value={shell}
        values={shells}
        onChange={setShell}
        name={(s) => s}
      />
      <Field
        label={intl.formatMessage(m.consoleUser)}
        description={intl.formatMessage(m.consoleUserHelp)}
      >
        <Input
          value={user}
          onChange={(e) => setUser(e.target.value)}
          spellCheck={false}
          autoComplete="off"
          translate="no"
          className="max-w-xs font-mono"
        />
      </Field>
      <Button type="button" className="self-start" onClick={() => void open()}>
        <SquareTerminal aria-hidden="true" />
        {intl.formatMessage(m.consoleOpen)}
      </Button>
    </div>
  );
}
