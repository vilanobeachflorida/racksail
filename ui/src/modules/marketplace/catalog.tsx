import { useQuery } from "@tanstack/react-query";
import { type ComponentType, type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// Most of the module's words are its screens', so they have a catalog of
// their own that loads with the first screen rather than with the shell,
// which keeps only what the sidebar, the home screen, the command bar and the
// inbox show.
const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./screens/messages/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/**
 * Loads the screens' words, English with any translation on top, as the
 * panel loads its own catalogs; pseudo-locales are made from the English.
 */
export async function loadMarketplaceMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadMarketplaceMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/**
 * Shows its children with the screens' words beside the shell's, once they
 * have loaded, and a skeleton meanwhile.
 */
export function MarketplaceMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["marketplace-messages", locale],
    queryFn: () => loadMarketplaceMessages(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError) {
    // The screen's error boundary says what went wrong.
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

/**
 * A screen, card or tab with the panel's screen messages beside the
 * module's, for the change previews it shares with the panel's screens,
 * and with the module's own screens' words.
 */
export function withMarketplaceMessages<P extends object>(
  Screen: ComponentType<P>,
  fallback?: ReactNode,
): ComponentType<P> {
  return function WithMarketplaceMessages(props: P) {
    return (
      <ScreenMessages {...(fallback !== undefined ? { fallback } : {})}>
        <MarketplaceMessages {...(fallback !== undefined ? { fallback } : {})}>
          <Screen {...props} />
        </MarketplaceMessages>
      </ScreenMessages>
    );
  };
}
