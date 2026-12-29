import { useQueryClient } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { ServerWaiting } from "../power/waiting";
import { stickKey } from "./api";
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

/** Waits for the server to be back from a restart, in the words of what it restarts for. */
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
  const values = { pool: "", name: "", ...restart };
  return (
    <ServerWaiting
      words={{
        title: intl.formatMessage(words[restart.for].title, values),
        help: intl.formatMessage(words[restart.for].help, values),
        late: intl.formatMessage(m("stick.waitLate")),
        failed: intl.formatMessage(m("stick.waitFailed")),
      }}
      to={to}
      job={restart.job}
      onAgain={() => {
        void queryClient.invalidateQueries({ queryKey: stickKey });
        onAgain();
      }}
    />
  );
}
