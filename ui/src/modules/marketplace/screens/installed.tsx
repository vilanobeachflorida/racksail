import { Link } from "@tanstack/react-router";
import { PackageCheck, Store } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { type Installation, needsAttention, paths, useAccounts, useInstallations } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import {
  FlagBadges,
  InstallationState,
  ItemIcon,
  KindBadge,
  placeName,
  ToggleGroup,
} from "../parts";

type Show = "all" | "upgrades" | "attention";

/** The accounts' names by ID, for saying where things are installed. */
export function useAccountNames(): ReadonlyMap<string, string> {
  const accounts = useAccounts();
  return useMemo(
    () => new Map((accounts.data ?? []).map((a) => [a.id, a.spec.name || a.spec.slug || a.id])),
    [accounts.data],
  );
}

/** One installed item in a list, leading to its screen. */
export function InstallationRow({
  inst,
  accounts,
  showPlace = true,
}: {
  inst: Installation;
  accounts: ReadonlyMap<string, string>;
  showPlace?: boolean;
}) {
  const intl = useIntl();
  return (
    <li className="flex flex-wrap items-center gap-3 border-border border-b py-3 last:border-b-0">
      <ItemIcon
        catalog={inst.catalog ?? ""}
        item={inst.item}
        hasIcon={Boolean(inst.catalog)}
        size="sm"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <Link to={paths.installation(inst.id)} className="font-medium text-primary hover:underline">
          {inst.name}
        </Link>
        <span className="text-muted-foreground text-xs">
          {showPlace
            ? intl.formatMessage(m("marketplace.installed.versionAt"), {
                version: inst.version,
                place: placeName(intl, inst, accounts),
              })
            : intl.formatMessage(m("marketplace.browse.version"), { version: inst.version })}
        </span>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <KindBadge kind={inst.itemKind} />
        {inst.upgrade ? (
          <Badge variant="accent">
            {inst.upgrade === inst.version
              ? intl.formatMessage(m("marketplace.installed.revision"))
              : intl.formatMessage(m("marketplace.installed.upgrade"), { version: inst.upgrade })}
          </Badge>
        ) : null}
        <FlagBadges broken={inst.broken} unmaintained={inst.unmaintained} />
        <InstallationState phase={inst.phase} />
      </div>
    </li>
  );
}

/**
 * What is installed from catalogs and modules' recipes, into accounts and
 * onto the server, with what needs someone first: upgrades, items that
 * don't work and those their catalog flags.
 */
function Installed() {
  const intl = useIntl();
  const list = useInstallations();
  const accounts = useAccountNames();
  const [show, setShow] = useState<Show>("all");
  const all = list.data ?? [];
  const counts = {
    all: all.length,
    upgrades: all.filter((i) => i.upgrade).length,
    attention: all.filter(needsAttention).length,
  };
  const shown = all.filter((i) =>
    show === "upgrades" ? Boolean(i.upgrade) : show === "attention" ? needsAttention(i) : true,
  );
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("marketplace.installed.title"))}
          </h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("marketplace.installed.description"))}
          </p>
        </div>
        {/* With nothing installed, browsing is the empty list's one step. */}
        {list.isError || all.length > 0 ? (
          <Button asChild>
            <Link to={paths.browse} activeOptions={{ exact: true }}>
              <Store aria-hidden="true" />
              {intl.formatMessage(m("marketplace.installed.browse"))}
            </Link>
          </Button>
        ) : null}
      </header>
      {list.isPending ? (
        <Skeleton className="h-48 w-full" />
      ) : list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("marketplace.installed.failed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : all.length === 0 ? (
        <EmptyState
          icon={PackageCheck}
          title={intl.formatMessage(m("marketplace.installed.empty"))}
          description={intl.formatMessage(m("marketplace.installed.emptyHelp"))}
          action={
            <Button asChild>
              <Link to={paths.browse} activeOptions={{ exact: true }}>
                {intl.formatMessage(m("marketplace.installed.browse"))}
              </Link>
            </Button>
          }
        />
      ) : (
        <>
          <ToggleGroup label={intl.formatMessage(m("marketplace.installed.show"))}>
            {(["all", "upgrades", "attention"] as const).map((s) => (
              <Button
                key={s}
                size="sm"
                variant={show === s ? "secondary" : "ghost"}
                aria-pressed={show === s}
                onClick={() => setShow(s)}
              >
                {intl.formatMessage(m("marketplace.installed.filter"), {
                  show: s,
                  count: counts[s],
                })}
              </Button>
            ))}
          </ToggleGroup>
          {shown.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("marketplace.installed.none"), { show })}
            </p>
          ) : (
            <ul className="rounded-lg border border-border bg-card px-4">
              {shown.map((inst) => (
                <InstallationRow key={inst.id} inst={inst} accounts={accounts} />
              ))}
            </ul>
          )}
        </>
      )}
    </div>
  );
}

export default withMarketplaceMessages(Installed);
