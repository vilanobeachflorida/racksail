import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The shell loads what the sidebar and the home screen show of the module
// before it renders, and what the command bar, the inbox and the assistant
// show, with its kinds' words, once it has. The screens' words are in a
// catalog of their own that loads with the first of them, and the messages
// of the module's error codes in messages/errors, which only other
// languages load: the panel's answers explain errors in English themselves.
const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./screens/messages/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/**
 * Loads the screens' words, English with any translation on top, as the
 * panel loads its own catalogs; pseudo-locales are made from the English.
 */
export async function loadMonitoringMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadMonitoringMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/**
 * Shows its children with the screens' words beside the shell's once they
 * have loaded, and the fallback meanwhile.
 */
export function MonitoringMessages({
  children,
  fallback = <ScreenSkeleton />,
  optional = false,
}: {
  children: ReactNode;
  fallback?: ReactNode;
  /**
   * Keeps showing the fallback when the words can't load, for what other
   * screens show, such as the home screen's card, rather than failing them.
   */
  optional?: boolean;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["monitoring-messages", locale],
    queryFn: () => loadMonitoringMessages(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError && !optional) {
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
