import { Link, useParams } from "@tanstack/react-router";
import { ArrowLeft, Download, ExternalLink, HeartPulse, PackageX } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { isMissing } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { type Item, type Place, paths, recipeOf, useItem } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import {
  FitList,
  FlagBadges,
  InstallationState,
  ItemIcon,
  KindBadge,
  LicenseLabel,
  PermissionsList,
  selector,
  ThemeSwatches,
  ToggleGroup,
  TrustBadge,
} from "../parts";

/** Who may install an item where it can go: into one of their accounts, or onto the server. */
export function useInstallPlaces(item: Pick<Item, "places" | "kind"> | undefined): Place[] {
  const allowed = usePermission();
  const places = (item?.places ?? []) as Place[];
  return places.filter((place) => {
    const installation = place === "account" ? "core.installation" : "core.server_installation";
    if (!allowed(`${installation}.create`)) {
      return false;
    }
    if (item?.kind === "addon") {
      return allowed(place === "account" ? "core.account_addon.create" : "core.addon.create");
    }
    if (item?.kind === "theme") {
      return allowed("core.theme.update") || allowed("core.theme.create");
    }
    return true;
  });
}

/** Why an item can't be installed now, or nothing when it can. */
export function blockerOf(
  intl: ReturnType<typeof useIntl>,
  item: Item,
  places: readonly Place[],
): string | undefined {
  if (item.broken) {
    return intl.formatMessage(m("marketplace.item.cantBroken"));
  }
  if ((item.places ?? []).length === 0) {
    return intl.formatMessage(m("marketplace.item.cantAnywhere"));
  }
  if (places.length === 0) {
    return intl.formatMessage(m("marketplace.item.cantYou"));
  }
  if (!item.fit.ok) {
    return intl.formatMessage(m("marketplace.item.cantFit"));
  }
  if (item.kind === "addon" && !item.addon?.program) {
    return intl.formatMessage(m("marketplace.item.cantProgram"));
  }
  return undefined;
}

/** The file name of a download's URL. */
function fileName(url: string): string {
  try {
    return decodeURIComponent(new URL(url).pathname.split("/").pop() || url);
  } catch {
    return url;
  }
}

/**
 * An item's description before it is installed: what it is and who looks
 * after it, its license, whether it fits this server, everything an
 * add-on asks for, a theme's colors, what installing it downloads and how
 * it's checked, and where it is installed already.
 */
function ItemScreen() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const { catalog, item: id } = useParams({ strict: false }) as { catalog: string; item: string };
  const [place, setPlace] = useState<Place | undefined>(undefined);
  const query = useItem(catalog, id, place);
  const item = query.data;
  const places = useInstallPlaces(item);
  const back = (
    <Button asChild variant="ghost" className="w-fit">
      <Link activeOptions={{ exact: true }} to={paths.browse}>
        <ArrowLeft className="rtl:rotate-180" aria-hidden="true" />
        {intl.formatMessage(m("marketplace.item.back"))}
      </Link>
    </Button>
  );
  if (query.isPending) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4" aria-busy="true">
        <Skeleton className="h-16 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (query.isError || !item) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4">
        {back}
        {isMissing(query.error) ? (
          <EmptyState
            headingLevel={1}
            icon={PackageX}
            title={intl.formatMessage(m("marketplace.item.missing"))}
            description={intl.formatMessage(m("marketplace.item.missingHelp"))}
          />
        ) : (
          <ErrorState
            headingLevel={1}
            title={intl.formatMessage(m("marketplace.item.failed"))}
            error={query.error}
            onRetry={() => void query.refetch()}
          />
        )}
      </div>
    );
  }
  const recipe = recipeOf(item);
  const blocker = blockerOf(intl, item, places);
  const moduleOff = (item.fit.checks ?? []).some((c) => c.check === "module" && !c.ok);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      {back}
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 items-start gap-4">
          <ItemIcon catalog={item.catalog} item={item.id} hasIcon={Boolean(item.icon)} size="lg" />
          <div className="flex min-w-0 flex-col gap-1">
            <h1 className="font-semibold text-2xl">{item.name}</h1>
            <p className="text-muted-foreground">{item.summary}</p>
            <div className="mt-1 flex flex-wrap items-center gap-1.5">
              <KindBadge kind={item.kind} />
              <Badge variant="neutral">
                {intl.formatMessage(m("marketplace.browse.version"), { version: item.version })}
              </Badge>
              <LicenseLabel licenseClass={item.licenseClass} />
              <TrustBadge official={item.official} catalogTitle={item.catalogTitle} />
              <FlagBadges
                featured={item.featured}
                broken={item.broken}
                unmaintained={item.unmaintained}
              />
            </div>
          </div>
        </div>
        <div className="flex flex-col items-end gap-1">
          {blocker ? (
            <Button disabled aria-describedby="marketplace-blocker">
              <Download aria-hidden="true" />
              {intl.formatMessage(m("marketplace.item.install"))}
            </Button>
          ) : (
            <Button asChild>
              <Link to={paths.install(item.catalog, item.id)}>
                <Download aria-hidden="true" />
                {intl.formatMessage(m("marketplace.item.install"))}
              </Link>
            </Button>
          )}
          {blocker ? (
            <p id="marketplace-blocker" className="max-w-xs text-end text-muted-foreground text-xs">
              {blocker}
            </p>
          ) : null}
        </div>
      </header>

      {item.broken ? (
        <Alert tone="danger" title={intl.formatMessage(m("marketplace.item.brokenTitle"))}>
          {intl.formatMessage(m("marketplace.item.broken"))}
        </Alert>
      ) : null}
      {item.unmaintained ? (
        <Alert tone="warning" title={intl.formatMessage(m("marketplace.item.unmaintainedTitle"))}>
          {intl.formatMessage(m("marketplace.item.unmaintained"))}
        </Alert>
      ) : null}
      {item.notice ? (
        <section
          data-critical=""
          className="critical-area flex flex-col gap-1 rounded-lg border-2 border-critical-warning p-4 text-sm"
        >
          <h2 className="font-semibold">
            {intl.formatMessage(m("marketplace.license.noticeTitle"), {
              class: selector(item.licenseClass),
            })}
          </h2>
          <p>{item.notice}</p>
        </section>
      ) : null}
      {item.trust === "third-party" ? (
        <Alert tone="info">
          {intl.formatMessage(m("marketplace.item.thirdParty"), { catalog: item.catalogTitle })}
        </Alert>
      ) : null}

      <div className="grid gap-6 lg:grid-cols-[3fr_2fr]">
        <div className="flex min-w-0 flex-col gap-6">
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("marketplace.item.about"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              {recipe.description ? <p className="text-sm">{recipe.description}</p> : null}
              <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("marketplace.item.license"))}
                </dt>
                <dd>
                  {intl.formatMessage(m("marketplace.item.licenseValue"), {
                    license: item.license,
                    class: selector(item.licenseClass),
                  })}
                </dd>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("marketplace.item.catalog"))}
                </dt>
                <dd>{item.catalogTitle}</dd>
                {(item.maintainers ?? []).length > 0 ? (
                  <>
                    <dt className="text-muted-foreground">
                      {intl.formatMessage(m("marketplace.item.maintainers"))}
                    </dt>
                    <dd>
                      {intl.formatList(
                        (item.maintainers ?? []).map((mt) =>
                          mt.github ? (
                            <a
                              key={mt.name}
                              href={`https://github.com/${mt.github}`}
                              target="_blank"
                              rel="noreferrer"
                              className="text-primary hover:underline"
                            >
                              {mt.name}
                            </a>
                          ) : (
                            mt.name
                          ),
                        ),
                        { type: "conjunction" },
                      )}
                    </dd>
                  </>
                ) : null}
                {(item.categories ?? []).length > 0 ? (
                  <>
                    <dt className="text-muted-foreground">
                      {intl.formatMessage(m("marketplace.item.categories"))}
                    </dt>
                    <dd>{intl.formatList(item.categories ?? [], { type: "conjunction" })}</dd>
                  </>
                ) : null}
              </dl>
              {recipe.homepage || recipe.source ? (
                <div className="flex flex-wrap gap-4 text-sm">
                  {recipe.homepage ? (
                    <a
                      href={recipe.homepage}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex items-center gap-1 text-primary hover:underline"
                    >
                      {intl.formatMessage(m("marketplace.item.homepage"))}
                      <ExternalLink className="size-3" aria-hidden="true" />
                    </a>
                  ) : null}
                  {recipe.source ? (
                    <a
                      href={recipe.source}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex items-center gap-1 text-primary hover:underline"
                    >
                      {intl.formatMessage(m("marketplace.item.source"))}
                      <ExternalLink className="size-3" aria-hidden="true" />
                    </a>
                  ) : null}
                </div>
              ) : null}
            </CardContent>
          </Card>

          {item.addon ? <PermissionsList addon={item.addon} /> : null}

          {item.theme ? (
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("marketplace.item.colors"))}</CardTitle>
              </CardHeader>
              <CardContent>
                <ThemeSwatches theme={item.theme} />
              </CardContent>
            </Card>
          ) : null}

          {(recipe.downloads ?? []).length > 0 ? (
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("marketplace.item.downloads"))}</CardTitle>
              </CardHeader>
              <CardContent>
                <ul className="flex flex-col gap-2 text-sm">
                  {(recipe.downloads ?? []).map((d) => (
                    <li key={d.url} className="flex flex-col gap-0.5">
                      <span className="break-all font-mono text-xs" translate="no">
                        {fileName(d.url)}
                      </span>
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(
                          m(
                            d.signature
                              ? "marketplace.item.downloadSigned"
                              : "marketplace.item.download",
                          ),
                          {
                            size: f.bytes(d.size),
                            host: (() => {
                              try {
                                return new URL(d.url).host;
                              } catch {
                                return d.url;
                              }
                            })(),
                            signature: d.signature?.type ?? "",
                          },
                        )}
                      </span>
                    </li>
                  ))}
                </ul>
              </CardContent>
            </Card>
          ) : null}
        </div>

        <div className="flex min-w-0 flex-col gap-6">
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("marketplace.item.fit"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              {(item.places ?? []).length > 1 ? (
                <ToggleGroup label={intl.formatMessage(m("marketplace.item.fitFor"))}>
                  {((item.places ?? []) as Place[]).map((p) => (
                    <Button
                      key={p}
                      size="sm"
                      variant={item.place === p ? "secondary" : "ghost"}
                      aria-pressed={item.place === p}
                      onClick={() => setPlace(p)}
                    >
                      {intl.formatMessage(m("marketplace.item.place"), { place: p })}
                    </Button>
                  ))}
                </ToggleGroup>
              ) : null}
              <FitList
                fit={item.fit}
                {...(moduleOff && allowed("core.module.update")
                  ? {
                      action: (
                        <Button asChild variant="outline" size="sm" className="w-fit">
                          <Link to="/settings/modules">
                            {intl.formatMessage(m("marketplace.item.openModules"))}
                          </Link>
                        </Button>
                      ),
                    }
                  : {})}
              />
            </CardContent>
          </Card>

          {(recipe.health ?? []).length > 0 ? (
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("marketplace.item.health"))}</CardTitle>
              </CardHeader>
              <CardContent>
                <ul className="flex flex-col gap-2 text-sm">
                  {(recipe.health ?? []).map((h) => (
                    <li key={`${h.type}:${h.target}`} className="flex items-start gap-2">
                      <HeartPulse
                        className="mt-0.5 size-4 shrink-0 text-muted-foreground"
                        aria-hidden="true"
                      />
                      <span>
                        {intl.formatMessage(m("marketplace.item.check"), {
                          type: h.type,
                          target: (
                            <code
                              key="target"
                              className="break-all font-mono text-xs"
                              translate="no"
                            >
                              {h.target}
                            </code>
                          ),
                        })}
                      </span>
                    </li>
                  ))}
                </ul>
              </CardContent>
            </Card>
          ) : null}

          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("marketplace.item.installed"))}</CardTitle>
            </CardHeader>
            <CardContent>
              {(item.installed ?? []).length === 0 ? (
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("marketplace.item.notInstalled"))}
                </p>
              ) : (
                <ul className="flex flex-col gap-2">
                  {(item.installed ?? []).map((inst) => (
                    <li
                      key={inst.id}
                      className="flex flex-wrap items-center justify-between gap-2 text-sm"
                    >
                      <Link
                        to={paths.installation(inst.id)}
                        className="text-primary hover:underline"
                      >
                        {intl.formatMessage(m("marketplace.item.installedAt"), {
                          version: inst.version,
                          place: inst.scope.level,
                        })}
                      </Link>
                      <InstallationState phase={inst.phase} />
                    </li>
                  ))}
                </ul>
              )}
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  );
}

export default withMarketplaceMessages(ItemScreen);
