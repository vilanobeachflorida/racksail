import type { IntlShape, MessageDescriptor } from "react-intl";
import type { Formatters } from "@/lib/format";
import type { AlertReason, ServiceCheck, Warning } from "./api";
import { m } from "./ids";
import { formatUnit } from "./parts";

// The panel's answers say what monitoring found in English, for logs and
// notifications. The screens say it in the person's language from what the
// answers carry besides: a warning's kind and values, an alert's reason and
// a check's problem. The English stays the fallback for what carries none,
// such as records kept before they did.

const warningKinds: Record<Warning["kind"], MessageDescriptor> = {
  disk_full: m("monitoring.kinds.settings.values.warnings.off.disk_full"),
  memory_creep: m("monitoring.kinds.settings.values.warnings.off.memory_creep"),
  restart_loop: m("monitoring.kinds.settings.values.warnings.off.restart_loop"),
  error_spike: m("monitoring.kinds.settings.values.warnings.off.error_spike"),
  login_attack: m("monitoring.kinds.settings.values.warnings.off.login_attack"),
  mail_volume: m("monitoring.kinds.settings.values.warnings.off.mail_volume"),
  kernel_error: m("monitoring.kinds.settings.values.warnings.off.kernel_error"),
};

/** The name of a kind of early warning, such as "A disk filling up". */
export function warningKindName(intl: IntlShape, kind: string): string {
  const message = warningKinds[kind as Warning["kind"]];
  return message ? intl.formatMessage(message) : kind;
}

/** What an early warning says, from its kind and values. */
export function warningText(
  intl: IntlShape,
  f: Formatters,
  w: Warning,
): { title: string; message: string } {
  const v = w.values ?? {};
  const has = (...keys: string[]) => keys.every((k) => typeof v[k] === "number");
  const num = (k: string) => v[k] ?? 0;
  const name = w.name || w.target || "";
  const size = (bytes: number) => f.bytes(bytes, { binary: true });
  const fallback = { title: w.title, message: w.message };
  switch (w.kind) {
    case "disk_full": {
      if (!has("percent", "used", "capacity")) {
        return fallback;
      }
      const percent = f.percent(num("percent") / 100, 0);
      const capacity = size(num("capacity"));
      const left = size(Math.max(0, num("capacity") - num("used")));
      if (num("percent") >= 95) {
        return {
          title: intl.formatMessage(m("monitoring.warning.diskAlmostFull"), { name }),
          message: w.forecast
            ? intl.formatMessage(m("monitoring.warning.diskAlmostFullGrowing"), {
                percent,
                capacity,
                left,
                when: f.dateTime(new Date(w.forecast.fullAt)),
              })
            : intl.formatMessage(m("monitoring.warning.diskAlmostFullMessage"), {
                percent,
                capacity,
                left,
              }),
        };
      }
      if (!w.forecast) {
        return fallback;
      }
      // As the warning was last found, so a cleared one reads as it did.
      const seconds =
        (new Date(w.forecast.fullAt).getTime() - new Date(w.updated).getTime()) / 1000;
      return {
        title: intl.formatMessage(m("monitoring.warning.diskFills"), {
          name,
          duration: f.duration(Math.max(0, seconds)),
        }),
        message: intl.formatMessage(m("monitoring.warning.diskFillsMessage"), {
          perDay: size(w.forecast.perDay),
          percent,
          when: f.dateTime(new Date(w.forecast.fullAt)),
        }),
      };
    }
    case "memory_creep":
      return has("from", "to")
        ? {
            title: intl.formatMessage(m("monitoring.warning.memoryCreep"), { name }),
            message: intl.formatMessage(m("monitoring.warning.memoryCreepMessage"), {
              from: size(num("from")),
              to: size(num("to")),
            }),
          }
        : fallback;
    case "restart_loop":
      return has("restarts", "total")
        ? {
            title: intl.formatMessage(m("monitoring.warning.restartLoop"), { name }),
            message: intl.formatMessage(m("monitoring.warning.restartLoopMessage"), {
              restarts: num("restarts"),
              total: num("total"),
            }),
          }
        : fallback;
    case "error_spike":
      return has("errors", "usual")
        ? {
            title: intl.formatMessage(m("monitoring.warning.errorSpike"), { name }),
            message: intl.formatMessage(m("monitoring.warning.errorSpikeMessage"), {
              errors: num("errors"),
              usual: intl.formatNumber(num("usual"), { maximumFractionDigits: 1 }),
            }),
          }
        : fallback;
    case "login_attack": {
      if (!has("failures", "panel", "ssh")) {
        return fallback;
      }
      const sources = w.sources ?? [];
      const values = { failures: num("failures"), panel: num("panel"), ssh: num("ssh") };
      return {
        title: intl.formatMessage(m("monitoring.warning.loginAttack")),
        message:
          sources.length > 0
            ? intl.formatMessage(m("monitoring.warning.loginAttackFrom"), {
                ...values,
                sources: intl.formatList(sources),
              })
            : intl.formatMessage(m("monitoring.warning.loginAttackMessage"), values),
      };
    }
    case "mail_volume":
      return has("messages", "usual")
        ? {
            title: w.name
              ? intl.formatMessage(m("monitoring.warning.mailVolume"), { name: w.name })
              : intl.formatMessage(m("monitoring.warning.mailVolumeServer")),
            message: intl.formatMessage(m("monitoring.warning.mailVolumeMessage"), {
              messages: num("messages"),
              usual: intl.formatNumber(num("usual"), { maximumFractionDigits: 0 }),
            }),
          }
        : fallback;
    case "kernel_error":
      return w.kernel && has("errors", "oopses", "lockups", "hardware", "corrected")
        ? kernelErrorText(intl, f, w.kernel, num)
        : fallback;
  }
  return fallback;
}

/** What a warning of kernel errors says, a sentence for each kind of error. */
function kernelErrorText(
  intl: IntlShape,
  f: Formatters,
  kernel: NonNullable<Warning["kernel"]>,
  num: (k: string) => number,
): { title: string; message: string } {
  const sentences: string[] = [];
  const count = (id: MessageDescriptor, n: number) => {
    if (n > 0) {
      sentences.push(intl.formatMessage(id, { count: n }));
    }
  };
  count(m("monitoring.warning.kernelOopses"), num("oopses"));
  count(m("monitoring.warning.kernelLockups"), num("lockups"));
  count(
    num("corrected") === num("hardware")
      ? m("monitoring.warning.kernelCorrected")
      : m("monitoring.warning.kernelHardware"),
    num("hardware"),
  );
  const latest = f.dateTime(new Date(kernel.latest));
  sentences.push(
    num("errors") === 1
      ? intl.formatMessage(m("monitoring.warning.kernelOnce"), { when: latest, line: kernel.line })
      : intl.formatMessage(m("monitoring.warning.kernelBetween"), {
          first: f.dateTime(new Date(kernel.first)),
          latest,
          line: kernel.line,
        }),
  );
  sentences.push(intl.formatMessage(m("monitoring.warning.kernelAdvice")));
  return {
    title: intl.formatMessage(m("monitoring.warning.kernelError"), { errors: num("errors") }),
    message: sentences.join(" "),
  };
}

const metricReasons: Record<
  "no_value" | "above" | "below" | "value",
  [MessageDescriptor, MessageDescriptor]
> = {
  no_value: [m("monitoring.reason.noValue"), m("monitoring.reason.noValueOf")],
  above: [m("monitoring.reason.above"), m("monitoring.reason.aboveOf")],
  below: [m("monitoring.reason.below"), m("monitoring.reason.belowOf")],
  value: [m("monitoring.reason.value"), m("monitoring.reason.valueOf")],
};

const plainReasons: Partial<Record<AlertReason["code"], MessageDescriptor>> = {
  off: m("monitoring.reason.off"),
  checks_up: m("monitoring.reason.checksUp"),
  check_gone: m("monitoring.reason.checkGone"),
  services_up: m("monitoring.reason.servicesUp"),
  no_warnings: m("monitoring.reason.noWarnings"),
  no_updates: m("monitoring.reason.noUpdates"),
  no_vulnerabilities: m("monitoring.reason.noVulnerabilities"),
};

/**
 * Why an alert fires or doesn't, from its reason and the value it was
 * evaluated at; the English detail when it has no reason.
 */
export function alertReasonText(
  intl: IntlShape,
  f: Formatters,
  reason: AlertReason | undefined,
  value: number | undefined,
  detail: string | undefined,
): string {
  const fallback = detail ?? "";
  if (!reason) {
    return fallback;
  }
  const plain = plainReasons[reason.code];
  if (plain) {
    return intl.formatMessage(plain);
  }
  const count = reason.count ?? 0;
  const names = intl.formatList(reason.names ?? []);
  switch (reason.code) {
    case "no_value":
    case "above":
    case "below":
    case "value": {
      const unit = formatUnit(intl, f, reason.unit ?? "");
      const [plainMessage, ofTarget] = metricReasons[reason.code];
      if (reason.code !== "no_value" && value === undefined) {
        return fallback;
      }
      if ((reason.code === "above" || reason.code === "below") && reason.threshold === undefined) {
        return fallback;
      }
      return intl.formatMessage(reason.target ? ofTarget : plainMessage, {
        metric: reason.metric ?? "",
        target: reason.target ?? "",
        value: value === undefined ? "" : unit(value),
        threshold: reason.threshold === undefined ? "" : unit(reason.threshold),
      });
    }
    case "checks_down":
      return intl.formatMessage(m("monitoring.reason.checksDown"), { count, names });
    case "services_down":
      return intl.formatMessage(m("monitoring.reason.servicesDown"), { count, names });
    case "warnings":
      return intl.formatMessage(m("monitoring.reason.warnings"), {
        count,
        names: intl.formatList((reason.names ?? []).map((k) => warningKindName(intl, k))),
      });
    case "events":
    case "few_events":
      return intl.formatMessage(m("monitoring.reason.events"), {
        count,
        window: f.duration((reason.windowMinutes ?? 0) * 60),
      });
    case "updates":
      return intl.formatMessage(m("monitoring.reason.updates"), { count, names });
    case "vulnerabilities":
      return intl.formatMessage(m("monitoring.reason.vulnerabilities"), { count });
  }
  return fallback;
}

/** What a check's last run found wrong, as a service's check or a check's status says it. */
export interface CheckProblem {
  problem?: string;
  detail?: string;
  expect?: string;
  error?: string;
  type?: string;
  /** How many days the certificate the run saw has left. */
  certificateDays?: number;
}

const plainProblems: Record<string, MessageDescriptor> = {
  timeout: m("monitoring.problem.timeout"),
  unresolved: m("monitoring.problem.unresolved"),
  not_public: m("monitoring.problem.notPublic"),
  no_public_address: m("monitoring.problem.noPublicAddress"),
  refused: m("monitoring.problem.refused"),
  text: m("monitoring.problem.text"),
  certificate_untrusted: m("monitoring.problem.untrusted"),
  tls: m("monitoring.problem.tls"),
  redirects: m("monitoring.problem.redirects"),
};

/**
 * Why a check failed, in the person's language when its problem is one the
 * panel names; otherwise the error as the system put it, such as a
 * network's own message.
 */
export function checkProblemText(intl: IntlShape, c: CheckProblem): string | undefined {
  const fallback = c.error || undefined;
  const plain = c.problem ? plainProblems[c.problem] : undefined;
  if (plain) {
    return intl.formatMessage(plain);
  }
  switch (c.problem) {
    case "status":
      if (!c.detail) {
        return fallback;
      }
      return c.expect
        ? intl.formatMessage(m("monitoring.problem.statusNot"), {
            status: c.detail,
            expect: c.expect,
          })
        : intl.formatMessage(m("monitoring.problem.status"), { status: c.detail });
    case "certificate_expiring":
      return c.certificateDays === undefined
        ? intl.formatMessage(m("monitoring.problem.expiringSoon"))
        : intl.formatMessage(m("monitoring.problem.expiring"), { days: c.certificateDays });
    case "address":
      return c.detail && c.expect
        ? intl.formatMessage(m("monitoring.problem.address"), {
            addresses: c.detail,
            expect: c.expect,
          })
        : fallback;
    case "unit_state":
      return c.detail
        ? intl.formatMessage(m("monitoring.problem.unitState"), {
            state: c.detail,
            expect: c.expect || "active",
          })
        : fallback;
  }
  return fallback;
}

/** A service's check's problem. */
export function serviceCheckProblem(intl: IntlShape, c: ServiceCheck): string | undefined {
  return checkProblemText(intl, {
    ...(c.problem ? { problem: c.problem } : {}),
    ...(c.detail ? { detail: c.detail } : {}),
    ...(c.expect ? { expect: c.expect } : {}),
    ...(c.error ? { error: c.error } : {}),
    type: c.type,
  });
}

/** A bot's name, with the panel's words for the bots it groups or can't name. */
export function botName(intl: IntlShape, name: string): string {
  if (name === "Other") {
    return intl.formatMessage(m("monitoring.bots.otherBots"));
  }
  if (name === "-" || name === "") {
    return intl.formatMessage(m("monitoring.bots.noAgent"));
  }
  return name;
}
