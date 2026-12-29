import { useQuery } from "@tanstack/react-query";
import { type ComponentType, type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// Most of the builder's words are its screens', so they have a catalog of
// their own that loads with the first of them rather than with the shell,
// which keeps only what the sidebar, the home card, the command bar, the
// assistant and the settings index show, and the words of its kinds.
const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./screens/messages/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/**
 * Loads the screens' words, English with any translation on top, as the
 * panel loads its own catalogs; pseudo-locales are made from the English.
 */
export async function loadBuilderMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadBuilderMessages(defaultLocale),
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
export function BuilderMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["builder-messages", locale],
    queryFn: () => loadBuilderMessages(locale),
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

/** A screen, tab or settings page of the builder with its screens' words. */
export function withBuilderMessages<P extends object>(Screen: ComponentType<P>): ComponentType<P> {
  return function WithBuilderMessages(props: P) {
    return (
      <BuilderMessages>
        <Screen {...props} />
      </BuilderMessages>
    );
  };
}
