import { useId, useState } from "react";
import { useIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem, Switch } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import { list, type Machine, useTargets } from "../../api";
import type { Change } from "../../change";
import { m } from "../../m";

/** What the radio group knows a server by: the panel's own has no ID. */
const keyOf = (server: string | undefined) => server || "panel";

/**
 * Moving a machine to another server of the cluster: the servers it can
 * go to, those it can't with why, and whether it can go while it runs,
 * then the move's preview.
 */
export function MigrateDialog({
  kind,
  machine,
  change,
  onClose,
}: {
  kind: Kind;
  machine: Machine;
  change: Change;
  onClose: () => void;
}) {
  const intl = useIntl();
  const liveId = useId();
  const targets = useTargets(machine.id, true);
  const servers = list(targets.data?.servers);
  const [chosen, setChosen] = useState("");
  const [live, setLive] = useState(true);
  const name = machine.spec.name;
  const running = machine.status?.state === "running";
  const target = servers.find((s) => !s.current && keyOf(s.server) === chosen && s.moves);
  const others = servers.filter((s) => !s.current);
  const canLive = Boolean(target?.live) && running;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) {
          onClose();
        }
      }}
    >
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(m("vms.migrate.title"), { name })}</DialogTitle>
          <DialogDescription>{intl.formatMessage(m("vms.migrate.help"))}</DialogDescription>
        </DialogHeader>
        {targets.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : targets.isError ? (
          <ErrorState
            title={intl.formatMessage(m("vms.migrate.failed"))}
            error={targets.error}
            onRetry={() => void targets.refetch()}
          />
        ) : others.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("vms.migrate.none"))}
            description={intl.formatMessage(m("vms.migrate.noneHelp"))}
          />
        ) : (
          <div className="flex flex-col gap-4">
            <RadioGroup
              value={chosen}
              onValueChange={setChosen}
              aria-label={intl.formatMessage(m("vms.migrate.servers"))}
            >
              {others.map((s) => {
                const id = `${liveId}-${keyOf(s.server)}`;
                return (
                  <div key={keyOf(s.server)} className="flex items-start gap-3">
                    <RadioGroupItem
                      id={id}
                      value={keyOf(s.server)}
                      disabled={!s.moves}
                      className="mt-0.5"
                    />
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <Label htmlFor={id}>
                        {s.name}
                        {s.address ? (
                          <code className="font-mono font-normal text-muted-foreground text-xs">
                            {s.address}
                          </code>
                        ) : null}
                      </Label>
                      <StatusDot
                        status={s.online ? "ok" : "off"}
                        label={intl.formatMessage(
                          s.online ? m("vms.migrate.online") : m("vms.migrate.offline"),
                        )}
                        className="text-xs"
                      />
                      {s.reason ? (
                        <p className="text-muted-foreground text-xs">
                          {intl.formatMessage(
                            s.moves ? m("vms.migrate.notLive") : m("vms.migrate.cant"),
                            { reason: s.reason },
                          )}
                        </p>
                      ) : null}
                    </div>
                  </div>
                );
              })}
            </RadioGroup>
            <div className="flex items-start gap-3">
              <Switch
                id={liveId}
                checked={canLive && live}
                disabled={!canLive}
                onCheckedChange={setLive}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={liveId}>{intl.formatMessage(m("vms.migrate.live"))}</Label>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(
                    running ? m("vms.migrate.liveHelp") : m("vms.migrate.stoppedHelp"),
                  )}
                </p>
              </div>
            </div>
          </div>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {intl.formatMessage(m("vms.migrate.cancel"))}
          </Button>
          <Button
            disabled={!target}
            onClick={() => {
              if (!target) {
                return;
              }
              onClose();
              change.action(
                {
                  title: intl.formatMessage(m("vms.migrate.reviewTitle"), {
                    name,
                    server: target.name,
                  }),
                  description: intl.formatMessage(
                    canLive && live ? m("vms.migrate.reviewLive") : m("vms.migrate.reviewStopped"),
                  ),
                },
                kind,
                machine,
                "migrate",
                { server: target.server ?? "", live: canLive && live },
              );
            }}
          >
            {intl.formatMessage(m("vms.migrate.preview"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
