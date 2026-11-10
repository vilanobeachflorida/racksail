import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The shell loads only the module's name, its rail, its routes' titles,
// its home card's title and the command bar's slash commands before it
// renders, from messages/en.json, and the words of its rest, such as its
// commands, inbox actions and hints, from messages/rest after that. The
// dock's, the home card's and the screens' words are in a catalog of their
// own that loads with the first of them, and the messages of the module's
// error codes in messages/errors, which only other languages load: the
// panel's answers explain errors in English.
const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./screens/messages/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/**
 * Loads the dock's and the screens' words, English with any translation on
 * top, as the panel loads its own catalogs; pseudo-locales are made from
 * the English.
 */
export async function loadAiMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadAiMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/**
 * Shows its children with the module's words beside the shell's once they
 * have loaded, and the fallback meanwhile.
 */
export function AiMessages({
  children,
  fallback = <ScreenSkeleton />,
  optional = false,
}: {
  children: ReactNode;
  fallback?: ReactNode;
  /** Keeps showing the fallback when the words can't load, as the dock does, rather than failing. */
  optional?: boolean;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["ai-messages", locale],
    queryFn: () => loadAiMessages(locale),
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
