import { type ComponentType, type ReactNode, useEffect, useMemo, useState } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";
import english from "./screens/messages/en.json";

// The mail screens' words load with the screens, as the identity screens'
// do, so the panel's first load carries only the few the module's entry
// needs. English comes with the screens; other languages load the first
// time they're shown.
const translations = import.meta.glob<Messages>(
  ["./screens/messages/*.json", "!./screens/messages/en.json"],
  { import: "default" },
);

const loaded = new Map<string, Messages>([[defaultLocale, english]]);

/** The mail screens' messages in a locale, translations on top of English. */
export async function mailMessages(locale: string): Promise<Messages> {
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

function MailCatalog({ children, fallback }: { children: ReactNode; fallback: ReactNode }) {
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
    void mailMessages(locale).then((messages) => {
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
    return <>{fallback}</>;
  }
  // The panel's formats, clock and time zone stay as they are.
  return (
    <IntlProvider
      locale={intl.locale}
      defaultLocale={intl.defaultLocale}
      messages={merged}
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
 * Adds the panel's screen messages, which its change previews and resource
 * screens use, and the mail screens' own to what it wraps, showing the
 * fallback until they have loaded. Every mail screen, card, tab and
 * settings page is wrapped in it.
 */
export function MailMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  return (
    <ScreenMessages fallback={fallback}>
      <MailCatalog fallback={fallback}>{children}</MailCatalog>
    </ScreenMessages>
  );
}

/** A mail screen with its messages, as a lazily loaded module route takes it. */
export function withMessages<P extends object>(Screen: ComponentType<P>, fallback?: ReactNode) {
  function WithMessages(props: P) {
    return (
      <MailMessages {...(fallback === undefined ? {} : { fallback })}>
        <Screen {...props} />
      </MailMessages>
    );
  }
  return WithMessages;
}
