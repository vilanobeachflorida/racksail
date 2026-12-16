import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert, Progress } from "@/design/components/ui/display";
import { codedText } from "@/lib/coded";
import { stickKey, useComeback } from "./api";
import { m } from "./messages";

/** What the server restarts for, with the pool or the server it's about, and the job that does it. */
export type Restart = { job?: string | undefined } & (
  | { for: "move"; pool: string }
  | { for: "back"; name: string }
  | { for: "copy" }
  | { for: "restart" }
);

const words = {
  move: { title: m("stick.waitMove"), help: m("stick.waitMoveHelp") },
  back: { title: m("stick.waitBack"), help: m("stick.waitBackHelp") },
  copy: { title: m("stick.waitCopy"), help: m("stick.waitCopyHelp") },
  restart: { title: m("stick.waitRestart"), help: m("stick.waitRestartHelp") },
};

/**
 * Takes the place of what asked for the restart until the server is back,
 * and loads a path afresh then. A restart that comes to nothing leads back
 * to what asked for it.
 */
export function Waiting({
  restart,
  to,
  onAgain,
}: {
  restart: Restart;
  to: string;
  onAgain: () => void;
}) {
  const intl = useIntl();
  const queryClient = useQueryClient();
  const { late, failed } = useComeback(to, restart.job);
  const title = useRef<HTMLHeadingElement>(null);
  // The button that asked went with what this takes the place of.
  useEffect(() => title.current?.focus(), []);
  const values = { pool: "", name: "", ...restart };
  if (failed) {
    return (
      <Alert
        tone="danger"
        title={intl.formatMessage(m("stick.waitFailed"))}
        actions={
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              void queryClient.invalidateQueries({ queryKey: stickKey });
              onAgain();
            }}
          >
            {intl.formatMessage(m("stick.waitAgain"))}
          </Button>
        }
      >
        {failed.error ? codedText(intl, failed.error) : null}
      </Alert>
    );
  }
  return (
    <section className="flex flex-col gap-3" aria-labelledby="stick-waiting">
      <h3 id="stick-waiting" ref={title} tabIndex={-1} className="font-medium">
        {intl.formatMessage(words[restart.for].title, values)}
      </h3>
      <Progress value={null} aria-labelledby="stick-waiting" />
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(words[restart.for].help, values)}
      </p>
      <p role="status" className="text-sm empty:hidden">
        {late ? intl.formatMessage(m("stick.waitLate")) : null}
      </p>
    </section>
  );
}
