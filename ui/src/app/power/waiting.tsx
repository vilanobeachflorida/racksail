import { type ReactNode, useEffect, useId, useRef } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert, Progress } from "@/design/components/ui/display";
import { designMessages } from "@/design/messages";
import { codedText } from "@/lib/coded";
import { useComeback } from "./comeback";

export interface WaitingWords {
  title: string;
  help: string;
  /** What to do when it takes unusually long. */
  late: string;
  /** What it says when the server doesn't stop after all, over the reason. */
  failed: string;
  /** What it says once the server doesn't answer, when it stays off until someone turns it on. */
  off?: { title: string; help: string };
}

/**
 * Takes the place of what had the server stop until it is back, and loads
 * a path afresh then. A stop that comes to nothing leads back to what asked
 * for it.
 */
export function ServerWaiting({
  words,
  headingLevel = 3,
  to,
  job,
  onAgain,
}: {
  words: WaitingWords;
  headingLevel?: 2 | 3;
  to: string;
  /** The job that has the server stop. */
  job?: string | undefined;
  onAgain: () => void;
}): ReactNode {
  const intl = useIntl();
  const { away, late, failed } = useComeback(to, job);
  const id = useId();
  const title = useRef<HTMLHeadingElement>(null);
  // The button that asked went with what this takes the place of.
  useEffect(() => title.current?.focus(), []);
  if (failed) {
    return (
      <Alert
        tone="danger"
        title={words.failed}
        actions={
          <Button size="sm" variant="outline" onClick={onAgain}>
            {intl.formatMessage(designMessages.retry)}
          </Button>
        }
      >
        {failed.error ? codedText(intl, failed.error) : null}
      </Alert>
    );
  }
  const off = away ? words.off : undefined;
  const Title = `h${headingLevel}` as const;
  return (
    <section className="flex flex-col gap-3" aria-labelledby={id}>
      <Title id={id} ref={title} tabIndex={-1} className="font-medium">
        {off?.title ?? words.title}
      </Title>
      {off ? null : <Progress value={null} aria-labelledby={id} />}
      <div role="status" className="flex flex-col gap-3 text-sm">
        <p className="text-muted-foreground">{off?.help ?? words.help}</p>
        {late && !off ? <p>{words.late}</p> : null}
      </div>
    </section>
  );
}
