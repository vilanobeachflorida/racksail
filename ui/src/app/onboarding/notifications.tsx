import { useQuery } from "@tanstack/react-query";
import { Send } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { AddChannel } from "../settings/notifications";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Channel = Schemas["CoreNotificationChannel"];

/** Sends a channel a test, so a mistyped address shows now, not at the first alert. */
function TestButton({ channel }: { channel: Channel }) {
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
        toast.success(intl.formatMessage(m.notificationsTestSent, { channel: name }));
      } else {
        toast.error(
          intl.formatMessage(m.notificationsTestFailed, {
            channel: name,
            reason: out.notification?.lastError ?? "",
          }),
        );
      }
    } catch (error) {
      toast.error(errorMessage(intl, error));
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
            <TestButton key={c.id} channel={c} />
          ))}
        </div>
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
