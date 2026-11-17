import { useQuery } from "@tanstack/react-query";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { AddChannel } from "../settings/notifications";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

/**
 * A channel for the server's alerts, such as email, a chat or a webhook,
 * with the form the notification settings use.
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
  const names = (channels.data?.items ?? []).map((c) => c.spec.name);
  if (names.length > 0) {
    return (
      <div className="flex flex-col items-start gap-3">
        <p className="text-sm">
          {intl.formatMessage(m.notificationsSet, { channels: intl.formatList(names) })}
        </p>
        <Button onClick={onDone}>{intl.formatMessage(m.continue)}</Button>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.notificationsHelp)}</p>
      <AddChannel onDone={onDone} />
    </div>
  );
}
