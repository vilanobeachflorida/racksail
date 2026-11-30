import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

/*
 * The words of the module's screens are a catalog of their own, which
 * loads the first time one of its screens, cards or tabs shows, the way
 * the panel's own screens have theirs: the shell loads only what it
 * shows itself, the module's name and navigation in messages/en.json
 * before it renders and its commands and kinds in messages/rest/en.json
 * after; the screens' words are in screens/messages/en.json.
 */

const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", {
  import: "default",
});

/** The screens' messages in a locale: English, with any translation on top. */
export async function loadClusterMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadClusterMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  const loaded = await Promise.all(
    layers.map((layer) => catalogs[`./screens/messages/${layer}.json`]?.() ?? Promise.resolve({})),
  );
  return Object.assign({}, ...loaded);
}

/**
 * Shows its children with the module's screens' words beside the rest,
 * once they have loaded, and the panel's screens' words, which the parts
 * the module's screens share with the panel's use, such as a resource's
 * phase.
 */
export function ClusterMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  return (
    <ScreenMessages fallback={fallback}>
      <ClusterCatalog fallback={fallback}>{children}</ClusterCatalog>
    </ScreenMessages>
  );
}

function ClusterCatalog({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["cluster", "messages", locale],
    queryFn: () => loadClusterMessages(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError) {
    // The route's error screen says what went wrong.
    throw loaded.error;
  }
  if (!messages) {
    return fallback;
  }
  return (
    <IntlProvider
      locale={intl.locale}
      defaultLocale={intl.defaultLocale}
      messages={messages}
      onError={intl.onError}
      {...(intl.timeZone ? { timeZone: intl.timeZone } : {})}
      formats={intl.formats}
      defaultFormats={intl.defaultFormats}
      textComponent={intl.textComponent}
    >
      {children}
    </IntlProvider>
  );
}
