import { Keyboard, Maximize, RotateCcw } from "lucide-react";
import { type KeyboardEvent, useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { StatusDot } from "@/design/components/ui/states";
import { m } from "../m";

type State = "connecting" | "open" | "closed";

/** A path of the panel as the WebSocket URL a SPICE channel connects to. */
export function webSocketURL(path: string, base: string = window.location.href): string {
  const url = new URL(path, base);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  return url.toString();
}

type Connection = { stop: () => void };

/**
 * A virtual machine's screen, with its keyboard and mouse, through the
 * SPICE project's client for the browser, which opens one WebSocket per
 * SPICE channel. Keys go to the machine while the screen has focus; Esc
 * then Tab leaves it, as in the terminal.
 */
export default function SpiceScreen({ path, label }: { path: string; label: string }) {
  const intl = useIntl();
  const screenId = `spice-${useId().replace(/[^A-Za-z0-9_-]/g, "")}`;
  const hintId = useId();
  const box = useRef<HTMLDivElement>(null);
  const connection = useRef<Connection | null>(null);
  const sendKeys = useRef<((c: Connection) => void) | null>(null);
  const [state, setState] = useState<State>("connecting");
  const [attempt, setAttempt] = useState(0);
  const escaped = useRef(false);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a new attempt connects again
  useEffect(() => {
    let stopped = false;
    setState("connecting");
    void import("@spice-project/spice-html5/src/main.js").then(
      ({ SpiceMainConn, sendCtrlAltDel }) => {
        if (stopped) {
          return;
        }
        sendKeys.current = (c) =>
          sendCtrlAltDel(c as unknown as InstanceType<typeof SpiceMainConn>);
        try {
          connection.current = new SpiceMainConn({
            uri: webSocketURL(path),
            password: "",
            screen_id: screenId,
            onsuccess: () => setState("open"),
            onerror: () => setState("closed"),
          });
        } catch {
          setState("closed");
        }
      },
    );
    return () => {
      stopped = true;
      try {
        connection.current?.stop();
      } catch {
        // The session had already ended.
      }
      connection.current = null;
      const screen = document.getElementById(screenId);
      if (screen) {
        screen.replaceChildren();
      }
    };
  }, [path, attempt, screenId]);

  // Keys go to the machine; Esc then Tab moves focus on, so the keyboard
  // never stays trapped in the screen.
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (
      event.key === "Tab" &&
      escaped.current &&
      !event.ctrlKey &&
      !event.altKey &&
      !event.metaKey
    ) {
      escaped.current = false;
      event.stopPropagation();
      return;
    }
    escaped.current = event.key === "Escape";
  };

  const status =
    state === "open"
      ? { status: "ok" as const, label: m("vms.console.connected") }
      : state === "connecting"
        ? { status: "pending" as const, label: m("vms.console.connecting") }
        : { status: "off" as const, label: m("vms.console.closed") };
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <StatusDot status={status.status} label={intl.formatMessage(status.label)} />
        <div className="flex flex-wrap gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={state !== "open"}
            onClick={() => {
              if (connection.current && sendKeys.current) {
                sendKeys.current(connection.current);
              }
            }}
          >
            <Keyboard aria-hidden="true" />
            {intl.formatMessage(m("vms.console.ctrlAltDel"))}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={state !== "open"}
            onClick={() => void box.current?.requestFullscreen?.()}
          >
            <Maximize aria-hidden="true" />
            {intl.formatMessage(m("vms.console.fullScreen"))}
          </Button>
          {state === "closed" ? (
            <Button variant="outline" size="sm" onClick={() => setAttempt((n) => n + 1)}>
              <RotateCcw aria-hidden="true" />
              {intl.formatMessage(m("vms.console.reconnect"))}
            </Button>
          ) : null}
        </div>
      </div>
      <div
        ref={box}
        className="overflow-auto rounded-lg border border-border bg-surface-sunken"
        onKeyDownCapture={onKeyDown}
      >
        <div
          id={screenId}
          role="application"
          aria-label={label}
          aria-describedby={hintId}
          className="min-h-96 [&_canvas]:focus-visible:focus-ring"
        />
      </div>
      <p id={hintId} className="text-muted-foreground text-xs">
        {intl.formatMessage(m("vms.console.screenHint"))}
      </p>
    </div>
  );
}
