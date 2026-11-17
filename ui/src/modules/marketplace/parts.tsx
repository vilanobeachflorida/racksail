import {
  Ban,
  Eye,
  KeyRound,
  Network,
  Package,
  PencilLine,
  Puzzle,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Webhook,
} from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Badge } from "@/design/components/ui/display";
import { type Status, StatusDot } from "@/design/components/ui/states";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  type AddonInfo,
  type DataScope,
  type Fit,
  type FitCheck,
  type Installation,
  iconURL,
  type ThemePreview,
} from "./api";
import { m } from "./messages";

/**
 * An item's icon from its catalog, or a plain one when it has none or it
 * doesn't load. Icons are decoration: the item's name is always beside it.
 */
export function ItemIcon({
  catalog,
  item,
  hasIcon,
  size = "md",
}: {
  catalog: string;
  item: string;
  hasIcon: boolean;
  size?: "sm" | "md" | "lg";
}) {
  const [failed, setFailed] = useState(false);
  const box = size === "lg" ? "size-14" : size === "sm" ? "size-8" : "size-10";
  if (!hasIcon || failed) {
    return (
      <span
        className={cn(
          "flex shrink-0 items-center justify-center rounded-lg bg-muted text-muted-foreground",
          box,
        )}
        aria-hidden="true"
      >
        <Package className="size-1/2" />
      </span>
    );
  }
  return (
    <img
      src={iconURL(catalog, item)}
      alt=""
      className={cn("shrink-0 rounded-lg bg-muted object-contain p-1", box)}
      loading="lazy"
      onError={() => setFailed(true)}
    />
  );
}

/**
 * A value as a select of the messages names it: ICU selectors can't hold
 * dashes, so open-source is open_source there.
 */
export function selector(value: string): string {
  return value.replaceAll("-", "_");
}

/** A row of toggle buttons that narrow down what a screen shows, named for screen readers. */
export function ToggleGroup({ label, children }: { label: string; children: ReactNode }) {
  return (
    <fieldset className="flex flex-wrap gap-1">
      <legend className="sr-only">{label}</legend>
      {children}
    </fieldset>
  );
}

/** What sort of item it is, in a word. */
export function KindBadge({ kind }: { kind: string }) {
  const intl = useIntl();
  return (
    <Badge variant="outline">
      {intl.formatMessage(m("marketplace.kind"), { kind: selector(kind) })}
    </Badge>
  );
}

/**
 * An item's license class. Anything that isn't open source wears the
 * protected palette, since license labels are safety-critical: no theme
 * can make them look like something else.
 */
export function LicenseLabel({ licenseClass, quiet }: { licenseClass: string; quiet?: boolean }) {
  const intl = useIntl();
  const text = intl.formatMessage(m("marketplace.license.class"), {
    class: selector(licenseClass),
  });
  if (licenseClass === "open-source") {
    return quiet ? null : <Badge variant="neutral">{text}</Badge>;
  }
  return (
    <span
      data-critical=""
      className="critical-area inline-flex w-fit shrink-0 items-center gap-1 whitespace-nowrap rounded-full border border-critical-warning px-2 py-0.5 font-medium text-xs"
    >
      <ShieldAlert className="size-3 text-critical-warning" aria-hidden="true" />
      {text}
    </span>
  );
}

/** Whether an item comes from Racksail's own catalog, or which other one. */
export function TrustBadge({
  official,
  catalogTitle,
  quiet,
}: {
  official: boolean;
  catalogTitle: string;
  quiet?: boolean;
}) {
  const intl = useIntl();
  if (official) {
    return quiet ? null : (
      <Badge variant="outline">
        <ShieldCheck aria-hidden="true" />
        {intl.formatMessage(m("marketplace.trust.official"))}
      </Badge>
    );
  }
  return (
    <Badge variant="outline">
      {intl.formatMessage(m("marketplace.trust.thirdParty"), { catalog: catalogTitle })}
    </Badge>
  );
}

/** What the catalog's maintainers say of an item: featured, broken or unmaintained. */
export function FlagBadges({
  featured,
  broken,
  unmaintained,
}: {
  featured?: boolean | undefined;
  broken?: boolean | undefined;
  unmaintained?: boolean | undefined;
}) {
  const intl = useIntl();
  return (
    <>
      {broken ? (
        <Badge variant="danger">{intl.formatMessage(m("marketplace.flag.broken"))}</Badge>
      ) : null}
      {unmaintained ? (
        <Badge variant="warning">{intl.formatMessage(m("marketplace.flag.unmaintained"))}</Badge>
      ) : null}
      {featured && !broken && !unmaintained ? (
        <Badge variant="accent">
          <Sparkles aria-hidden="true" />
          {intl.formatMessage(m("marketplace.flag.featured"))}
        </Badge>
      ) : null}
    </>
  );
}

/** The color each phase of an installation is shown in. */
export const phaseStatus: Record<string, Status> = {
  ready: "ok",
  degraded: "warning",
  failed: "error",
  pending: "pending",
  applying: "pending",
  deleting: "off",
};

/** How an installed item is doing, in a word and a color. */
export function InstallationState({ phase, hideLabel }: { phase: string; hideLabel?: boolean }) {
  const intl = useIntl();
  return (
    <StatusDot
      status={phaseStatus[phase] ?? "unknown"}
      label={intl.formatMessage(m("marketplace.phase"), { phase })}
      {...(hideLabel ? { hideLabel } : {})}
    />
  );
}

/** Where an installation is: an account, by its name when known, or the server. */
export function placeName(
  intl: ReturnType<typeof useIntl>,
  inst: Pick<Installation, "scope">,
  accounts: ReadonlyMap<string, string>,
): string {
  if (inst.scope.level !== "account") {
    return intl.formatMessage(m("marketplace.place.server"));
  }
  return intl.formatMessage(m("marketplace.place.account"), {
    account: accounts.get(inst.scope.id ?? "") ?? inst.scope.id ?? "",
  });
}

/** What one check of an item's fit found, in the person's words. */
function fitText(intl: ReturnType<typeof useIntl>, f: ReturnType<typeof useFormat>, c: FitCheck) {
  const mb = (n: number | undefined) => f.bytes((n ?? 0) * 1024 * 1024, { binary: true });
  switch (c.check) {
    case "module":
      return intl.formatMessage(
        m(c.ok ? "marketplace.fit.module.ok" : "marketplace.fit.module.off"),
        {
          module: c.name ?? "",
        },
      );
    case "memory":
      return intl.formatMessage(
        m(
          !c.ok
            ? "marketplace.fit.memory.short"
            : c.tight
              ? "marketplace.fit.memory.tight"
              : "marketplace.fit.memory.ok",
        ),
        { need: mb(c.needMB), have: mb(c.haveMB), free: mb(c.freeMB) },
      );
    case "disk":
      return intl.formatMessage(
        m(c.ok ? "marketplace.fit.disk.ok" : "marketplace.fit.disk.short"),
        {
          need: mb(c.needMB),
          have: mb(c.haveMB),
          path: c.path ?? "",
        },
      );
    case "arch":
      return intl.formatMessage(
        m(c.ok ? "marketplace.fit.arch.ok" : "marketplace.fit.arch.wrong"),
        {
          arch: intl.formatList(c.arch ?? [], { type: c.ok ? "conjunction" : "disjunction" }),
          have: c.have ?? "",
        },
      );
    case "feature": {
      // A select's cases can't have dashes, as x86-64-v2 does.
      const feature = intl.formatMessage(m("marketplace.fit.feature.name"), {
        key: (c.name ?? "").replaceAll("-", "_"),
        feature: c.name ?? "",
      });
      return intl.formatMessage(
        m(c.ok ? "marketplace.fit.feature.ok" : "marketplace.fit.feature.missing"),
        { feature },
      );
    }
  }
  return c.message;
}

/** Whether an item fits this server, check by check. */
export function FitList({ fit, action }: { fit: Fit; action?: ReactNode }) {
  const intl = useIntl();
  const f = useFormat();
  const checks = fit.checks ?? [];
  if (checks.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("marketplace.fit.none"))}
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <ul className="flex flex-col gap-2">
        {checks.map((c, i) => (
          <li key={`${c.check}:${c.name ?? i}`} className="text-sm">
            <StatusDot
              status={!c.ok ? "error" : c.tight ? "warning" : "ok"}
              label={fitText(intl, f, c)}
            />
          </li>
        ))}
      </ul>
      {action}
    </div>
  );
}

/** A kind's name for people, from the panel's descriptions of kinds. */
function useKindWord(): (kind: string) => string {
  const labels = useKindLabels();
  return labels.kind;
}

/** What a data scope lets an add-on see. */
function readLine(intl: ReturnType<typeof useIntl>, kind: string, scope: DataScope): string[] {
  const out: string[] = [];
  if (scope.fields && scope.fields.length > 0) {
    out.push(
      intl.formatMessage(m("marketplace.permissions.readFields"), {
        kind,
        fields: intl.formatList(scope.fields, { type: "conjunction" }),
      }),
    );
  } else {
    out.push(intl.formatMessage(m("marketplace.permissions.readAll"), { kind }));
  }
  if (scope.labels && scope.fields && scope.fields.length > 0) {
    out.push(intl.formatMessage(m("marketplace.permissions.readLabels"), { kind }));
  }
  return out;
}

/** What a data scope lets an add-on change. */
function writeLines(intl: ReturnType<typeof useIntl>, kind: string, scope: DataScope): string[] {
  const whole =
    (scope.fields ?? []).length === 0 &&
    !scope.labels &&
    !scope.delete &&
    (scope.actions ?? []).length === 0;
  if (whole) {
    return [intl.formatMessage(m("marketplace.permissions.writeAll"), { kind })];
  }
  const out: string[] = [];
  if ((scope.fields ?? []).length > 0) {
    out.push(
      intl.formatMessage(m("marketplace.permissions.writeFields"), {
        kind,
        fields: intl.formatList(scope.fields ?? [], { type: "conjunction" }),
      }),
    );
  }
  if (scope.labels) {
    out.push(intl.formatMessage(m("marketplace.permissions.writeLabels"), { kind }));
  }
  if (scope.delete) {
    out.push(intl.formatMessage(m("marketplace.permissions.writeDelete"), { kind }));
  }
  if ((scope.actions ?? []).length > 0) {
    out.push(
      intl.formatMessage(m("marketplace.permissions.writeActions"), {
        kind,
        actions: intl.formatList(scope.actions ?? [], { type: "conjunction" }),
      }),
    );
  }
  return out;
}

/** One line of the permissions screen, marked when only a server admin may approve it. */
function PermissionLine({
  icon: Icon,
  children,
  adminOnly,
}: {
  icon: typeof Eye;
  children: ReactNode;
  adminOnly?: boolean;
}) {
  const intl = useIntl();
  return (
    <li className="flex items-start gap-2 text-sm">
      <Icon
        className={cn(
          "mt-0.5 size-4 shrink-0",
          adminOnly ? "text-critical-danger" : "text-critical-text",
        )}
        aria-hidden="true"
      />
      <span className="flex flex-col gap-0.5">
        <span>{children}</span>
        {adminOnly ? (
          <span className="font-medium text-critical-danger text-xs">
            {intl.formatMessage(m("marketplace.permissions.adminOnly"))}
          </span>
        ) : null}
      </span>
    </li>
  );
}

/** The defaults the add-on runtime gives an add-on whose manifest sets no limits. */
const defaultMemoryMB = 64;
const defaultCPU = "20%";

/**
 * Everything an add-on asks to see and do, as the person installing it
 * approves it: the hooks it takes part in changes with, what it sees and
 * changes, its secrets, the network and the server's resources, and what
 * it adds to the panel. A permission screen is safety-critical, so it wears
 * the protected palette.
 */
export function PermissionsList({ addon, children }: { addon: AddonInfo; children?: ReactNode }) {
  const intl = useIntl();
  const f = useFormat();
  const kindWord = useKindWord();
  const p = addon.permissions;
  const hooks = p.hooks ?? [];
  const adds: string[] = [];
  if ((addon.provides ?? []).length > 0) {
    adds.push(
      intl.formatMessage(m("marketplace.permissions.provides"), {
        what: intl.formatList(addon.provides ?? [], { type: "conjunction" }),
      }),
    );
  }
  if ((addon.ui ?? []).length > 0) {
    adds.push(
      intl.formatMessage(m("marketplace.permissions.ui"), { count: (addon.ui ?? []).length }),
    );
  }
  if ((addon.routes ?? []).length > 0) {
    adds.push(
      intl.formatMessage(m("marketplace.permissions.routes"), {
        count: (addon.routes ?? []).length,
      }),
    );
  }
  if ((addon.kinds ?? []).length > 0) {
    adds.push(
      intl.formatMessage(m("marketplace.permissions.kinds"), {
        kinds: intl.formatList(addon.kinds ?? [], { type: "conjunction" }),
      }),
    );
  }
  const memory = p.resources?.memoryMB ?? defaultMemoryMB;
  const cpu = p.resources?.cpu ?? defaultCPU;
  return (
    <section
      data-critical=""
      aria-labelledby={`permissions-${addon.id}`}
      className="critical-area flex flex-col gap-4 rounded-lg border-2 border-critical-border p-4"
    >
      <div className="flex flex-col gap-1">
        <h3 id={`permissions-${addon.id}`} className="font-semibold">
          {intl.formatMessage(m("marketplace.permissions.title"), { name: addon.name })}
        </h3>
        <p className="text-sm">{intl.formatMessage(m("marketplace.permissions.intro"))}</p>
      </div>
      <ul className="flex flex-col gap-2">
        {hooks.length > 0 ? (
          <PermissionLine icon={Webhook} adminOnly={hooks.includes("system")}>
            {intl.formatMessage(m("marketplace.permissions.hooks"), {
              levels: intl.formatList(
                hooks.map((level) =>
                  intl.formatMessage(m("marketplace.permissions.hookLevel"), { level }),
                ),
                { type: "conjunction" },
              ),
            })}
          </PermissionLine>
        ) : null}
        {(p.read ?? []).flatMap((scope) =>
          readLine(intl, kindWord(scope.kind), scope).map((text) => (
            <PermissionLine key={`read:${scope.kind}:${text}`} icon={Eye}>
              {text}
            </PermissionLine>
          )),
        )}
        {(p.write ?? []).flatMap((scope) =>
          writeLines(intl, kindWord(scope.kind), scope).map((text) => (
            <PermissionLine key={`write:${scope.kind}:${text}`} icon={PencilLine}>
              {text}
            </PermissionLine>
          )),
        )}
        {p.secrets ? (
          <PermissionLine icon={KeyRound} adminOnly>
            {intl.formatMessage(m("marketplace.permissions.secrets"))}
          </PermissionLine>
        ) : null}
        {p.override ? (
          <PermissionLine icon={ShieldAlert} adminOnly>
            {intl.formatMessage(m("marketplace.permissions.override"))}
          </PermissionLine>
        ) : null}
        <PermissionLine icon={(p.network ?? []).length > 0 ? Network : Ban}>
          {(p.network ?? []).length > 0
            ? intl.formatMessage(m("marketplace.permissions.network"), {
                hosts: intl.formatList(p.network ?? [], { type: "conjunction" }),
              })
            : intl.formatMessage(m("marketplace.permissions.noNetwork"))}
        </PermissionLine>
        <PermissionLine icon={Package}>
          {intl.formatMessage(m("marketplace.permissions.resources"), {
            memory: f.bytes(memory * 1024 * 1024, { binary: true }),
            cpu,
          })}
        </PermissionLine>
        {adds.map((text) => (
          <PermissionLine key={`adds:${text}`} icon={Puzzle}>
            {text}
          </PermissionLine>
        ))}
      </ul>
      {children}
    </section>
  );
}

/** The colors a theme's palette sets that the preview shows, in order. */
const swatchTokens = [
  "surface",
  "text",
  "brand",
  "accent",
  "success",
  "warning",
  "danger",
] as const;

/** One of a theme's palettes, as swatches of its main colors. */
function Palette({ title, palette }: { title: string; palette: Record<string, unknown> }) {
  const intl = useIntl();
  const surface = typeof palette.surface === "string" ? palette.surface : undefined;
  const text = typeof palette.text === "string" ? palette.text : undefined;
  return (
    <figure className="flex flex-col gap-2">
      <figcaption className="font-medium text-sm">{title}</figcaption>
      <div
        className="flex flex-col gap-3 rounded-lg border border-border p-3"
        style={surface ? { backgroundColor: surface, color: text } : undefined}
      >
        <ul className="flex flex-wrap gap-2">
          {swatchTokens.map((token) => {
            const color = palette[token];
            if (typeof color !== "string") {
              return null;
            }
            return (
              <li key={token} className="flex flex-col items-center gap-1 text-xs">
                <span
                  className="size-8 rounded-md border border-border"
                  style={{ backgroundColor: color }}
                  aria-hidden="true"
                />
                <span>{intl.formatMessage(m("marketplace.theme.token"), { token })}</span>
              </li>
            );
          })}
        </ul>
      </div>
    </figure>
  );
}

/** A theme's colors in light and dark mode, before it is installed. */
export function ThemeSwatches({ theme }: { theme: ThemePreview }) {
  const intl = useIntl();
  return (
    <div className="flex flex-col gap-3">
      <div className="grid gap-4 sm:grid-cols-2">
        <Palette
          title={intl.formatMessage(m("marketplace.theme.light"))}
          palette={theme.light as Record<string, unknown>}
        />
        <Palette
          title={intl.formatMessage(m("marketplace.theme.dark"))}
          palette={theme.dark as Record<string, unknown>}
        />
      </div>
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("marketplace.theme.files"), { count: theme.files })}
      </p>
    </div>
  );
}

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{ title: string; description?: string } | null>(null);
  const start = useCallback(
    (title: string, description: string | undefined, request: ChangeRequest) => {
      setWhat(description ? { title, description } : { title });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch(() => {});
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}
