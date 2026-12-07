import { Link } from "@tanstack/react-router";
import { ArrowDownToLine, ArrowUpFromLine, Cpu, HardDrive, MemoryStick } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Duration, When } from "@/app/screens/resources/values";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { StatTile } from "@/design/components/ui/states";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import { list, type Machine, machinePath } from "../../api";
import { m } from "../../m";
import { MachineState } from "../../shared";

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-1 gap-1 py-2 sm:grid-cols-[12rem_1fr] sm:gap-4">
      <dt className="text-muted-foreground text-sm">{label}</dt>
      <dd className="min-w-0 text-sm">{children}</dd>
    </div>
  );
}

/** How a machine boots, in words. */
function useFirmware(machine: Machine): string {
  const intl = useIntl();
  const fw = machine.spec.firmware;
  if (machine.spec.type !== "vm") {
    return intl.formatMessage(m("vms.overview.firmwareKernel"));
  }
  const parts = [
    fw?.type === "bios"
      ? intl.formatMessage(m("vms.overview.firmwareBios"))
      : fw?.secureBoot
        ? intl.formatMessage(m("vms.overview.firmwareSecure"))
        : intl.formatMessage(m("vms.overview.firmwareUefi")),
  ];
  if (fw?.tpm) {
    parts.push(intl.formatMessage(m("vms.overview.tpm")));
  }
  return intl.formatList(parts, { type: "conjunction" });
}

/** What a machine was made from, in words. */
function Source({ machine }: { machine: Machine }) {
  const intl = useIntl();
  const src = machine.spec.source;
  switch (src.type) {
    case "image":
      return (
        <span>
          {intl.formatMessage(m("vms.overview.fromImage"), {
            image: <code className="font-mono text-xs">{src.image ?? ""}</code>,
          })}
        </span>
      );
    case "clone":
      return src.machine ? (
        <span>
          {intl.formatMessage(m("vms.overview.fromClone"), {
            machine: (
              <Link
                to={machinePath(src.machine)}
                className="text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
              >
                {src.snapshot
                  ? intl.formatMessage(m("vms.overview.cloneSnapshot"), {
                      snapshot: src.snapshot,
                    })
                  : intl.formatMessage(m("vms.overview.cloneMachine"))}
              </Link>
            ),
          })}
        </span>
      ) : null;
    case "import":
      return (
        <span>
          {intl.formatMessage(m("vms.overview.fromImport"), { count: list(src.disks).length })}
        </span>
      );
    case "backup":
      return (
        <span>
          {intl.formatMessage(m("vms.overview.fromBackup"), {
            file: <code className="font-mono text-xs">{src.backup ?? ""}</code>,
          })}
        </span>
      );
  }
  return <span>{intl.formatMessage(m("vms.overview.fromEmpty"))}</span>;
}

/** What a machine is doing, what it uses and the hardware it has. */
export function OverviewTab({ machine }: { machine: Machine }) {
  const intl = useIntl();
  const f = useFormat();
  const s = machine.spec;
  const st = machine.status;
  const firmware = useFirmware(machine);
  const waiting = list(st?.conditions).some((c) => c.reason === "WaitingForNetwork");
  const usage = st?.usage;
  const running = st?.state === "running";
  const bytes = (n: number | undefined) => f.bytes(n ?? 0, { binary: true });
  const addresses = list(st?.addresses);
  const snapshots = list(st?.snapshots);
  const networks = list(s.networks);
  const behind = !machine.deletedAt && (st?.observedGeneration ?? 0) < machine.generation;
  return (
    <div className="flex flex-col gap-6">
      {waiting ? (
        <Alert tone="info" title={intl.formatMessage(m("vms.overview.waitingTitle"))}>
          {intl.formatMessage(m("vms.overview.waiting"))}
        </Alert>
      ) : null}
      {behind && !waiting ? (
        <Alert tone="info">{intl.formatMessage(m("vms.overview.applying"))}</Alert>
      ) : null}
      {st?.problem ? (
        <Alert tone="warning" title={intl.formatMessage(m("vms.overview.problemTitle"))}>
          {st.problem}
        </Alert>
      ) : null}
      {st?.phase === "ready" && st.message ? (
        <Alert tone="info">{codedText(intl, st)}</Alert>
      ) : null}
      {(st?.phase === "failed" || st?.phase === "degraded") && st.message ? (
        <Alert
          tone={st.phase === "failed" ? "danger" : "warning"}
          title={intl.formatMessage(m("vms.overview.failedTitle"), { phase: st.phase })}
        >
          {codedText(intl, st)}
        </Alert>
      ) : null}
      {running && usage ? (
        <div className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-5">
          <StatTile
            icon={Cpu}
            label={intl.formatMessage(m("vms.overview.cpuTime"))}
            value={<Duration seconds={usage.cpuSeconds ?? 0} />}
          />
          <StatTile
            icon={MemoryStick}
            label={intl.formatMessage(m("vms.overview.memoryUsed"))}
            value={bytes(usage.memoryBytes)}
          />
          <StatTile
            icon={HardDrive}
            label={intl.formatMessage(m("vms.overview.diskUsed"))}
            value={bytes(usage.diskBytes)}
          />
          <StatTile
            icon={ArrowDownToLine}
            label={intl.formatMessage(m("vms.overview.received"))}
            value={bytes(usage.rxBytes)}
          />
          <StatTile
            icon={ArrowUpFromLine}
            label={intl.formatMessage(m("vms.overview.sent"))}
            value={bytes(usage.txBytes)}
          />
        </div>
      ) : null}
      <div className="grid gap-6 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("vms.overview.status"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="divide-y divide-border">
              <Row label={intl.formatMessage(m("vms.overview.state"))}>
                <MachineState machine={machine} />
              </Row>
              {running && st?.startedAt ? (
                <Row label={intl.formatMessage(m("vms.overview.startedAt"))}>
                  <When time={st.startedAt} />
                </Row>
              ) : null}
              <Row label={intl.formatMessage(m("vms.overview.addresses"))}>
                {addresses.length === 0 ? (
                  <span className="text-muted-foreground">
                    {intl.formatMessage(m("vms.overview.noAddresses"))}
                  </span>
                ) : (
                  <ul className="flex flex-col gap-1">
                    {addresses.map((a) => (
                      <li
                        key={`${a.nic}-${a.address}`}
                        className="flex flex-wrap items-center gap-2"
                      >
                        <code className="font-mono text-xs">
                          {a.prefix ? `${a.address}/${a.prefix}` : a.address}
                        </code>
                        <Badge variant="outline">{a.nic}</Badge>
                      </li>
                    ))}
                  </ul>
                )}
              </Row>
              {st?.guest?.os ? (
                <Row label={intl.formatMessage(m("vms.overview.guest"))}>
                  {intl.formatMessage(m("vms.overview.guestOS"), {
                    os: st.guest.os,
                    version: st.guest.version ?? "",
                  })}
                </Row>
              ) : null}
              <Row label={intl.formatMessage(m("vms.overview.source"))}>
                <Source machine={machine} />
              </Row>
              <Row label={intl.formatMessage(m("vms.overview.snapshots"))}>
                {intl.formatMessage(m("vms.overview.snapshotCount"), { count: snapshots.length })}
              </Row>
              {machine.server ? (
                <Row label={intl.formatMessage(m("vms.overview.server"))}>
                  <code className="font-mono text-xs">{machine.server}</code>
                </Row>
              ) : null}
            </dl>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("vms.overview.hardware"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="divide-y divide-border">
              <Row label={intl.formatMessage(m("vms.overview.cpus"))}>
                {list(s.cpuSet).length > 0
                  ? intl.formatMessage(m("vms.overview.cpusPinned"), {
                      count: s.cpus,
                      cpus: list(s.cpuSet).join(", "),
                    })
                  : intl.formatMessage(m("vms.overview.cpuCount"), { count: s.cpus })}
              </Row>
              <Row label={intl.formatMessage(m("vms.overview.memory"))}>
                {s.hugepages
                  ? intl.formatMessage(m("vms.overview.memoryHugepages"), {
                      size: bytes(s.memoryMB * 1048576),
                    })
                  : bytes(s.memoryMB * 1048576)}
              </Row>
              <Row label={intl.formatMessage(m("vms.overview.firmware"))}>{firmware}</Row>
              <Row label={intl.formatMessage(m("vms.overview.disks"))}>
                <ul className="flex flex-col gap-1">
                  {list(s.disks).map((d) => (
                    <li key={d.name}>
                      {intl.formatMessage(m("vms.overview.disk"), {
                        name: d.name,
                        size: bytes(d.sizeGB * 1073741824),
                      })}
                    </li>
                  ))}
                </ul>
              </Row>
              <Row label={intl.formatMessage(m("vms.overview.networks"))}>
                {networks.length === 0 ? (
                  <span className="text-muted-foreground">
                    {intl.formatMessage(m("vms.overview.noNetworks"))}
                  </span>
                ) : (
                  <ul className="flex flex-col gap-1">
                    {networks.map((n) => {
                      const bridge = st?.bridges?.[n.name];
                      const mode = intl.formatMessage(m(`vms.network.${n.mode}`));
                      return (
                        <li key={n.name}>
                          {bridge
                            ? intl.formatMessage(m("vms.overview.nicBridge"), {
                                name: n.name,
                                mode,
                                bridge,
                              })
                            : intl.formatMessage(m("vms.overview.nic"), { name: n.name, mode })}
                        </li>
                      );
                    })}
                  </ul>
                )}
              </Row>
              <Row label={intl.formatMessage(m("vms.overview.autostart"))}>
                {s.autostart?.enabled
                  ? intl.formatMessage(m("vms.overview.autostartOn"), {
                      order: s.autostart.order ?? 0,
                    })
                  : intl.formatMessage(m("vms.overview.autostartOff"))}
              </Row>
              {running && usage?.processes ? (
                <Row label={intl.formatMessage(m("vms.overview.processes"))}>
                  <span className="tabular-nums">{f.number(usage.processes)}</span>
                </Row>
              ) : null}
            </dl>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
