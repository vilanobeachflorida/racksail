import { type ComponentType, type ReactNode, useEffect, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { ScreenMessages } from "@/app/screens/catalog";
import { Skeleton } from "@/design/components/ui/skeleton";
import { defaultLocale, I18nProvider, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";
import english from "./screens/messages/en.json";

// The network screens' words load with them, so the panel's first load
// carries only what the shell shows of the module: its name, commands,
// inbox items, the home card and its error codes. English comes with the
// screens; other languages load the first time they're needed.
const translations = import.meta.glob<Messages>(
  ["./screens/messages/*.json", "!./screens/messages/en.json"],
  { import: "default" },
);

const loaded = new Map<string, Messages>([[defaultLocale, english]]);

/** The network screens' messages in a locale, translations on top of English. */
export async function networkMessages(locale: string): Promise<Messages> {
  const cached = loaded.get(locale);
  if (cached) {
    return cached;
  }
  let messages: Messages;
  if (isPseudoLocale(locale)) {
    const { pseudoMessages } = await import("@/lib/pseudo");
    messages = pseudoMessages(english, locale);
  } else {
    const load = translations[`./screens/messages/${locale}.json`];
    messages = { ...english, ...(load ? await load() : {}) };
  }
  loaded.set(locale, messages);
  return messages;
}

/** Adds the network screens' messages to the panel's for what it wraps, once they've loaded. */
function NetworkMessages({
  children,
  fallback = <Skeleton className="h-64 w-full" />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const [ready, setReady] = useState<{ locale: string; messages: Messages } | null>(() => {
    const cached = loaded.get(locale);
    return cached ? { locale, messages: cached } : null;
  });
  useEffect(() => {
    if (ready?.locale === locale) {
      return;
    }
    let live = true;
    void networkMessages(locale).then((messages) => {
      if (live) {
        setReady({ locale, messages });
      }
    });
    return () => {
      live = false;
    };
  }, [locale, ready]);
  const outer = intl.messages as Messages;
  const merged = useMemo(() => ({ ...outer, ...(ready?.messages ?? {}) }), [outer, ready]);
  if (ready?.locale !== locale) {
    return fallback;
  }
  return (
    <I18nProvider locale={locale} messages={merged} onError={intl.onError}>
      {children}
    </I18nProvider>
  );
}

/**
 * A network screen, settings page or tab with the words it shows: the
 * panel's screens' messages, for the change previews and resource states
 * it shares with them, and the network screens' own.
 */
export function withNetworkMessages<P extends object>(Part: ComponentType<P>): ComponentType<P> {
  function WithMessages(props: P) {
    return (
      <ScreenMessages fallback={<Skeleton className="h-64 w-full" />}>
        <NetworkMessages>
          <Part {...props} />
        </NetworkMessages>
      </ScreenMessages>
    );
  }
  WithMessages.displayName = `WithNetworkMessages(${Part.displayName ?? Part.name})`;
  return WithMessages;
}

/**
 * Part of the module that shows outside its screens, such as the countdown
 * in front of every screen, with the network screens' words, showing
 * nothing until they've loaded.
 */
export function NetworkWords({ children }: { children: ReactNode }) {
  return <NetworkMessages fallback={null}>{children}</NetworkMessages>;
}
