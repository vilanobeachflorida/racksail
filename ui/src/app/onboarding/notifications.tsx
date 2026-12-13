import { useQuery } from "@tanstack/react-query";
import { Send } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { AddChannel, sendingFailure } from "../settings/notifications";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Channel = Schemas["CoreNotificationChannel"];

/**
 * Sends a channel a test, so a mistyped address shows now, not at the
 * first alert. Why one failed stays on the step, to fix it by.
 */
function TestButton({
  channel,
  onResult,
}: {
  channel: Channel;
  /** Why the test didn't get through, or null once one does. */
  onResult: (reason: string | null) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const [busy, setBusy] = useState(false);
  const name = channel.spec.name;
  const test = async () => {
    setBusy(true);
    try {
      const cs = await unwrap(
        api.POST("/api/v1/core/notification-channels/{id}/actions/test", {
          params: { path: { id: channel.id } },
        }),
      );
      const out = (cs.changes?.[0]?.output ?? {}) as { notification?: Schemas["Notification"] };
      if (out.notification?.state === "sent") {
        onResult(null);
        toast.success(intl.formatMessage(m.notificationsTestSent, { channel: name }));
      } else {
        onResult(out.notification ? sendingFailure(intl, out.notification) : "");
      }
    } catch (error) {
      onResult(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Button variant="outline" size="sm" busy={busy} onClick={() => void test()}>
      <Send aria-hidden="true" />
      {intl.formatMessage(m.notificationsTest, { channel: name })}
    </Button>
  );
}

/**
 * A channel for the server's alerts, such as email, a chat or a webhook,
 * with the form the notification settings use, and a test sent through it.
 */
export default function NotificationsStep({ onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  // Why each channel's last test failed, by the channel's ID.
  const [failed, setFailed] = useState<Record<string, string>>({});
  const channels = useQuery({
    queryKey: ["setup", "notification-channels"],
    queryFn: () => unwrap(api.GET("/api/v1/core/notification-channels")),
  });
  if (channels.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  const items = channels.data?.items ?? [];
  if (items.length > 0) {
    return (
      <div className="flex flex-col items-start gap-3">
        <p className="text-sm">
          {intl.formatMessage(m.notificationsSet, {
            channels: intl.formatList(items.map((c) => c.spec.name)),
          })}
        </p>
        <div className="flex flex-wrap gap-2">
          {items.map((c) => (
            <TestButton
              key={c.id}
              channel={c}
              onResult={(reason) =>
                setFailed(({ [c.id]: _, ...rest }) =>
                  reason === null ? rest : { ...rest, [c.id]: reason },
                )
              }
            />
          ))}
        </div>
        {items
          .filter((c) => failed[c.id] !== undefined)
          .map((c) => (
            <Alert
              key={c.id}
              tone="danger"
              title={intl.formatMessage(m.notificationsTestFailed, { channel: c.spec.name })}
            >
              {failed[c.id]}
            </Alert>
          ))}
        <Button onClick={onDone}>{intl.formatMessage(m.continue)}</Button>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.notificationsHelp)}</p>
      <AddChannel onDone={() => void channels.refetch()} />
    </div>
  );
}
