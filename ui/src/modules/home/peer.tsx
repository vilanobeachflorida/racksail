import { useQuery } from "@tanstack/react-query";
import { Download, KeyRound } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  changeSetOf,
  download,
  type PeerKeys,
  type PeerSpec,
  type PeerStatus,
  partsOf,
  peerConfig,
  rekeyPeer,
} from "./api";
import { HomeMessages } from "./catalog";
import { CopyButton, m, ShownOnce, useChange } from "./parts";

/**
 * A VPN peer's configuration: without its private key, which the panel
 * never kept, for a device that made its own keys; and new keys for a
 * device that lost them, whose configuration is shown once.
 */
function PeerConfiguration({ resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const change = useChange();
  const { spec, status } = partsOf<PeerSpec, PeerStatus>(resource);
  const [shown, setShown] = useState<PeerKeys | null>(null);
  const config = useQuery({
    queryKey: ["home", "vpn-peers", resource.id, "config", resource.revision],
    queryFn: () => peerConfig(api, resource.id),
  });
  if (shown?.config) {
    return (
      <ShownOnce
        title={intl.formatMessage(m("home.peer.rekeyed"), { name: spec.name })}
        text={shown.config}
        {...(shown.fileName ? { fileName: shown.fileName } : {})}
        {...(shown.qr ? { qr: shown.qr } : {})}
        note={intl.formatMessage(m("home.peers.addedHelp"))}
        onDone={() => setShown(null)}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <StatusDot
        status={spec.disabled ? "off" : status.connected ? "ok" : "unknown"}
        label={
          spec.disabled
            ? intl.formatMessage(m("home.peers.disabled"))
            : status.connected
              ? intl.formatMessage(m("home.peers.connected"), { from: status.endpoint ?? "" })
              : status.lastHandshake
                ? intl.formatMessage(m("home.peers.lastSeen"), {
                    when: format.relative(new Date(status.lastHandshake)),
                  })
                : intl.formatMessage(m("home.peers.never"))
        }
      />
      <Card aria-labelledby="home-peer-config">
        <CardHeader>
          <CardTitle id="home-peer-config">{intl.formatMessage(m("home.peer.config"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("home.peer.configHelp"))}
          </p>
          {config.isPending ? <Skeleton className="h-32 w-full" /> : null}
          {config.isError ? (
            <ErrorState
              title={intl.formatMessage(m("home.peer.configFailed"))}
              error={config.error}
              onRetry={() => void config.refetch()}
            />
          ) : null}
          {config.data ? (
            <>
              <div className="flex items-center gap-1">
                <CopyButton
                  text={config.data.config}
                  label={intl.formatMessage(m("home.once.copy"))}
                />
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => download(config.data.fileName, config.data.config)}
                >
                  <Download aria-hidden="true" />
                  {intl.formatMessage(m("home.once.download"), { file: config.data.fileName })}
                </Button>
              </div>
              <pre className="max-h-80 overflow-auto rounded-md border border-border bg-muted p-3 font-mono text-xs">
                {config.data.config}
              </pre>
            </>
          ) : null}
        </CardContent>
      </Card>
      {allowed("home.vpn_peer.keys") ? (
        <Card aria-labelledby="home-peer-rekey">
          <CardHeader>
            <CardTitle id="home-peer-rekey">{intl.formatMessage(m("home.peer.rekey"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="text-sm">{intl.formatMessage(m("home.peer.rekeyHelp"))}</p>
            <Button
              aria-haspopup="dialog"
              variant="outline"
              className="self-start"
              onClick={() =>
                change.start(
                  intl.formatMessage(m("home.peer.rekeyTitle"), { name: spec.name }),
                  intl.formatMessage(m("home.peer.rekeyHelp")),
                  {
                    send: async (options) => {
                      const out = await rekeyPeer(api, resource.id, options.dryRun === true);
                      if (!options.dryRun) {
                        setShown(out);
                      }
                      return changeSetOf(out);
                    },
                    carriesSecrets: true,
                  },
                )
              }
            >
              <KeyRound aria-hidden="true" />
              {intl.formatMessage(m("home.peer.rekeySubmit"))}
            </Button>
          </CardContent>
        </Card>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function PeerTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <PeerConfiguration {...props} />
    </HomeMessages>
  );
}
