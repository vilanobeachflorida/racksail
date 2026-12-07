import type { IntlShape, MessageDescriptor } from "react-intl";
import type { SeriesInfo } from "./api";
import { m } from "./ids";

/*
 * Which metrics are charted together, and what their series are called.
 * Each chart is about one target, as the panel records metrics: the server,
 * one of its disks, filesystems or network interfaces, something that runs,
 * which is a resource or a service, or a check. Metrics that share a chart
 * share a unit.
 */

/** One chart of a target's metrics. */
export interface MetricGroup {
  /** Unique among the charts of a target. */
  id: string;
  /** The chart's title, or a module's metric's own name. */
  title: MessageDescriptor | string;
  /** The metrics it draws, which share a unit. */
  names: string[];
}

/** The charts of the panel's own metrics, in the order they show. */
const families: readonly { id: string; title: MessageDescriptor; names: readonly string[] }[] = [
  { id: "cpu", title: m("monitoring.metric.cpu"), names: ["system.cpu"] },
  { id: "memory", title: m("monitoring.metric.memory"), names: ["system.memory.percent"] },
  { id: "load", title: m("monitoring.metric.load"), names: ["system.load"] },
  { id: "swap", title: m("monitoring.metric.swap"), names: ["system.swap"] },
  {
    id: "pressure",
    title: m("monitoring.metric.pressure"),
    names: ["system.pressure.cpu", "system.pressure.memory", "system.pressure.io"],
  },
  {
    id: "disk",
    title: m("monitoring.metric.diskIo"),
    names: ["system.disk.read", "system.disk.write"],
  },
  {
    id: "network",
    title: m("monitoring.metric.network"),
    names: ["system.net.rx", "system.net.tx"],
  },
  {
    id: "space",
    title: m("monitoring.metric.space"),
    names: ["system.fs.percent", "system.fs.inodes"],
  },
  { id: "spaceUsed", title: m("monitoring.metric.spaceUsed"), names: ["system.fs.used"] },
  { id: "resourceCpu", title: m("monitoring.metric.cpu"), names: ["resource.cpu"] },
  { id: "resourceMemory", title: m("monitoring.metric.memory"), names: ["resource.memory"] },
  {
    id: "resourceIo",
    title: m("monitoring.metric.diskIo"),
    names: ["resource.io.read", "resource.io.write"],
  },
  { id: "tasks", title: m("monitoring.metric.tasks"), names: ["resource.tasks"] },
  {
    id: "resourcePressure",
    title: m("monitoring.metric.pressure"),
    names: ["resource.pressure.cpu", "resource.pressure.memory", "resource.pressure.io"],
  },
  { id: "requests", title: m("monitoring.metric.requests"), names: ["edge.requests"] },
  { id: "bandwidth", title: m("monitoring.metric.bandwidth"), names: ["edge.bandwidth"] },
  { id: "errors", title: m("monitoring.metric.errors"), names: ["edge.errors"] },
  { id: "latency", title: m("monitoring.metric.latency"), names: ["edge.latency"] },
  { id: "up", title: m("monitoring.metric.up"), names: ["check.up"] },
  { id: "answerTime", title: m("monitoring.metric.answerTime"), names: ["check.latency"] },
];

/** The charts the timeline always offers for the server, recorded yet or not. */
export const serverFamilies: readonly string[] = ["cpu", "memory", "load", "swap", "pressure"];

/** What each of the panel's own metrics' series is called on a chart. */
const seriesNames: Record<string, MessageDescriptor> = {
  "system.cpu": m("monitoring.metric.cpu"),
  "system.memory.percent": m("monitoring.metric.memory"),
  "system.load": m("monitoring.metric.load"),
  "system.swap": m("monitoring.metric.swap"),
  "system.pressure.cpu": m("monitoring.metric.pressureCpu"),
  "system.pressure.memory": m("monitoring.metric.pressureMemory"),
  "system.pressure.io": m("monitoring.metric.pressureIo"),
  "system.disk.read": m("monitoring.metric.read"),
  "system.disk.write": m("monitoring.metric.written"),
  "system.net.rx": m("monitoring.metric.received"),
  "system.net.tx": m("monitoring.metric.sent"),
  "system.fs.percent": m("monitoring.metric.spaceShare"),
  "system.fs.inodes": m("monitoring.metric.inodes"),
  "system.fs.used": m("monitoring.metric.spaceUsed"),
  "resource.cpu": m("monitoring.metric.cpu"),
  "resource.memory": m("monitoring.metric.memory"),
  "resource.io.read": m("monitoring.metric.read"),
  "resource.io.write": m("monitoring.metric.written"),
  "resource.tasks": m("monitoring.metric.tasks"),
  "resource.pressure.cpu": m("monitoring.metric.pressureCpu"),
  "resource.pressure.memory": m("monitoring.metric.pressureMemory"),
  "resource.pressure.io": m("monitoring.metric.pressureIo"),
  "edge.requests": m("monitoring.metric.requests"),
  "edge.bandwidth": m("monitoring.metric.bandwidth"),
  "edge.errors": m("monitoring.metric.errors"),
  "edge.latency": m("monitoring.metric.latency"),
  "check.up": m("monitoring.metric.up"),
  "check.latency": m("monitoring.metric.answerTime"),
};

/** Whether a metric is a module's own, which the panel knows by its name alone. */
export function moduleMetric(name: string): boolean {
  return name.startsWith("racksail_");
}

/**
 * The charts of a target's series: the panel's own metrics by family, in
 * their order, each with the metrics recorded about it, then a chart for
 * each of the modules' own metrics, by name. Series about other targets
 * are left out; the server's target is empty.
 */
export function metricGroups(series: readonly SeriesInfo[], target: string): MetricGroup[] {
  const names = new Set(series.filter((s) => (s.target ?? "") === target).map((s) => s.name));
  const out: MetricGroup[] = [];
  for (const f of families) {
    const present = f.names.filter((n) => names.has(n));
    if (present.length > 0) {
      out.push({ id: f.id, title: f.title, names: present });
    }
  }
  for (const name of [...names].filter(moduleMetric).sort()) {
    out.push({ id: name, title: name, names: [name] });
  }
  return out;
}

/** The charts of families by their IDs, with every metric of each. */
export function familyGroups(ids: readonly string[]): MetricGroup[] {
  return ids.flatMap((id) => {
    const f = families.find((x) => x.id === id);
    return f ? [{ id: f.id, title: f.title, names: [...f.names] }] : [];
  });
}

/** A chart's title in the person's language. */
export function groupTitle(intl: IntlShape, group: MetricGroup): string {
  return typeof group.title === "string" ? group.title : intl.formatMessage(group.title);
}

/**
 * What a series is called on a chart: its metric's word, or a module's
 * metric's name, followed by the labels that tell its series apart.
 */
export function seriesLabel(
  intl: IntlShape,
  name: string,
  labels?: Readonly<Record<string, string>>,
): string {
  const word = seriesNames[name];
  const base = word ? intl.formatMessage(word) : name;
  const parts = Object.entries(labels ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `${k}=${v}`);
  return parts.length > 0 ? `${base} (${parts.join(", ")})` : base;
}

/** What a check's series are about: a check people added, or a service's own. */
export interface CheckTarget {
  target: string;
  /** The service whose check it is, by its key, for a service's own. */
  service?: string;
  /** The check's name within its service, for a service's own. */
  check?: string;
}

/**
 * Reads a check's target: a check people added is about its ID, and a
 * service's own check about "svc:", the service's key, a colon and the
 * check's name.
 */
export function checkTarget(target: string): CheckTarget {
  if (!target.startsWith("svc:")) {
    return { target };
  }
  const rest = target.slice("svc:".length);
  const at = rest.lastIndexOf(":");
  if (at <= 0) {
    return { target };
  }
  return { target, service: rest.slice(0, at), check: rest.slice(at + 1) };
}

/** The parts of the server the panel records metrics about, by the prefix of their metrics. */
export const serverParts = [
  { part: "disk", prefix: "system.disk." },
  { part: "filesystem", prefix: "system.fs." },
  { part: "interface", prefix: "system.net." },
] as const;
export type ServerPart = (typeof serverParts)[number]["part"];

/** The disks, filesystems and network interfaces series are about, each sorted. */
export function partTargets(series: readonly SeriesInfo[]): Record<ServerPart, string[]> {
  const out: Record<ServerPart, Set<string>> = {
    disk: new Set(),
    filesystem: new Set(),
    interface: new Set(),
  };
  for (const s of series) {
    const part = serverParts.find((p) => s.name.startsWith(p.prefix));
    if (part && s.target) {
      out[part.part].add(s.target);
    }
  }
  return {
    disk: [...out.disk].sort(),
    filesystem: [...out.filesystem].sort(),
    interface: [...out.interface].sort(),
  };
}
