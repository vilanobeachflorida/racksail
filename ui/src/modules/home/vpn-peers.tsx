import { Link } from "@tanstack/react-router";
import { UserPlus } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { words as designWords, useDesignIntl } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  addPeer,
  changeSetOf,
  kindNames,
  type PeerBody,
  type PeerKeys,
  type PeerSpec,
  type PeerStatus,
  partsOf,
  paths,
  type VPNSpec,
  type VPNStatus,
} from "./api";
import { HomeMessages } from "./catalog";
import { m, ShownOnce, useChange } from "./parts";

/** The networks a split tunnel reaches, as typed: separated by commas or spaces. */
function routesOf(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((r) => r.trim())
    .filter(Boolean);
}

/**
 * A VPN's peers, whether each is connected and how much it sent, and adding
 * one: the panel makes its keys and shows its configuration once, as text
 * and as the QR code the WireGuard apps scan.
 */
function Peers({ resource }: ResourceContext) {
  const intl = useIntl();
  const design = useDesignIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const kinds = useKinds();
  const peerKind = kinds.data?.find((k) => k.name === kindNames.peer);
  const list = useResourceList(peerKind, { vpn: resource.id });
  const { spec, status } = partsOf<VPNSpec, VPNStatus>(resource);
  const [name, setName] = useState("");
  const [tunnel, setTunnel] = useState<"vpn" | "full" | "split">("vpn");
  const [routes, setRoutes] = useState("");
  const [shown, setShown] = useState<PeerKeys | null>(null);
  const change = useChange();
  const peers = (list.data?.items ?? []).filter((p) => !p.deletedAt);
  const ready = status.phase === "ready" && Boolean(status.publicKey);
  if (shown?.config) {
    return (
      <ShownOnce
        title={intl.formatMessage(m("home.peers.added"), { name: name.trim() })}
        text={shown.config}
        {...(shown.fileName ? { fileName: shown.fileName } : {})}
        {...(shown.qr ? { qr: shown.qr } : {})}
        note={intl.formatMessage(m("home.peers.addedHelp"))}
        onDone={() => {
          setShown(null);
          setName("");
          setRoutes("");
        }}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {!ready ? <Alert tone="info">{intl.formatMessage(m("home.peers.notReady"))}</Alert> : null}
      {status.endpoint ? (
        <p className="text-sm">
          {intl.formatMessage(m("home.peers.endpoint"), {
            endpoint: status.endpoint,
            network: spec.network ?? "",
          })}
        </p>
      ) : (
        <Alert tone="warning">{intl.formatMessage(m("home.peers.noEndpoint"))}</Alert>
      )}
      {list.isPending && peerKind ? <Skeleton className="h-24 w-full" /> : null}
      {!list.isPending && peers.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.peers.none"))}
          description={intl.formatMessage(m("home.peers.noneHelp"))}
        />
      ) : null}
      {peers.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.peers.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.peers.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.peers.address"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.peers.state"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.peers.transfer"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {peers.map((p) => {
              const peer = partsOf<PeerSpec, PeerStatus>(p);
              return (
                <TableRow key={p.id}>
                  <TableCell>
                    <Link to={paths.peer(p.id)} className="font-medium hover:underline">
                      {peer.spec.name}
                    </Link>
                  </TableCell>
                  <TableCell className="font-mono">
                    {peer.status.address ?? peer.spec.address}
                  </TableCell>
                  <TableCell>
                    <StatusDot
                      status={peer.spec.disabled ? "off" : peer.status.connected ? "ok" : "unknown"}
                      label={
                        peer.spec.disabled
                          ? intl.formatMessage(m("home.peers.disabled"))
                          : peer.status.connected
                            ? intl.formatMessage(m("home.peers.connected"), {
                                from: peer.status.endpoint ?? "",
                              })
                            : peer.status.lastHandshake
                              ? intl.formatMessage(m("home.peers.lastSeen"), {
                                  when: format.relative(new Date(peer.status.lastHandshake)),
                                })
                              : intl.formatMessage(m("home.peers.never"))
                      }
                    />
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("home.peers.bytes"), {
                      sent: format.bytes(peer.status.sentBytes ?? 0),
                      received: format.bytes(peer.status.receivedBytes ?? 0),
                    })}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      ) : null}
      {allowed("home.vpn_peer.create") ? (
        <Card aria-labelledby="home-add-peer">
          <CardHeader>
            <CardTitle id="home-add-peer">{intl.formatMessage(m("home.peers.add"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <Form
              className="flex max-w-xl flex-col gap-3"
              onSubmit={(event) => {
                event.preventDefault();
                const body: PeerBody = {
                  name: name.trim(),
                  ...(tunnel === "vpn" ? {} : { tunnel }),
                  ...(tunnel === "split" && routesOf(routes).length > 0
                    ? { routes: routesOf(routes) }
                    : {}),
                };
                change.start(
                  intl.formatMessage(m("home.peers.addTitle"), {
                    name: body.name,
                    vpn: spec.interface,
                  }),
                  intl.formatMessage(m("home.peers.addHelp")),
                  {
                    send: async (options) => {
                      const out = await addPeer(api, resource.id, body, options.dryRun === true);
                      if (!options.dryRun) {
                        setShown(out);
                      }
                      return changeSetOf(out);
                    },
                    // The keys are made anew for each request, so applying
                    // sends it again rather than the preview.
                    carriesSecrets: true,
                  },
                );
              }}
            >
              <Field
                label={intl.formatMessage(m("home.peers.newName"))}
                description={intl.formatMessage(m("home.peers.newNameHelp"))}
                check={name.trim() ? undefined : design.formatMessage(designWords.formRequired)}
              >
                {(control) => (
                  <Input
                    {...control}
                    required
                    maxLength={64}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                )}
              </Field>
              <Field label={intl.formatMessage(m("home.peers.tunnel"))}>
                {(control) => (
                  <Select
                    value={tunnel}
                    onValueChange={(v) => setTunnel(v as "vpn" | "full" | "split")}
                  >
                    <SelectTrigger {...control}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="vpn">
                        {intl.formatMessage(m("home.peers.tunnelVpn"), {
                          tunnel: intl.formatMessage(
                            spec.tunnel === "split"
                              ? m("home.peers.tunnelSplit")
                              : m("home.peers.tunnelFull"),
                          ),
                        })}
                      </SelectItem>
                      <SelectItem value="full">
                        {intl.formatMessage(m("home.peers.tunnelFull"))}
                      </SelectItem>
                      <SelectItem value="split">
                        {intl.formatMessage(m("home.peers.tunnelSplit"))}
                      </SelectItem>
                    </SelectContent>
                  </Select>
                )}
              </Field>
              {tunnel === "split" ? (
                <Field
                  label={intl.formatMessage(m("home.peers.routes"))}
                  description={intl.formatMessage(m("home.peers.routesHelp"))}
                >
                  {(control) => (
                    <Input
                      {...control}
                      value={routes}
                      placeholder="192.168.1.0/24"
                      onChange={(e) => setRoutes(e.target.value)}
                    />
                  )}
                </Field>
              ) : null}
              <Button type="submit" className="self-start" disabled={!ready}>
                <UserPlus aria-hidden="true" />
                {intl.formatMessage(m("home.peers.submit"))}
              </Button>
            </Form>
          </CardContent>
        </Card>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function PeersTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Peers {...props} />
    </HomeMessages>
  );
}
