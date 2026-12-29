import { Link } from "@tanstack/react-router";
import { KeyRound, LogOut, ShieldCheck, UserRound } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { DeferredMenu, type MenuEntry } from "@/design/components/ui/deferred-menu";
import { toast } from "@/design/components/ui/toaster";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useMediaQuery } from "@/lib/media";
import { messages } from "../messages";
import { usePowerEntries } from "../power/menu";
import { page } from "./page";
import { useSession } from "./session";

/** The first letters of a name, for the menu's button. */
export function initials(name: string): string {
  const words = name.trim().split(/\s+/).filter(Boolean);
  const letters = words.length > 1 ? [words[0], words[words.length - 1]] : words;
  return letters
    .map((w) => [...(w ?? "")][0] ?? "")
    .join("")
    .toUpperCase();
}

/**
 * The signed-in person's menu: who they are, their account and security
 * settings, and signing out. On phones, whose top bar has no room for a
 * power button, it restarts the server and turns it off too.
 */
export function UserMenu() {
  const intl = useIntl();
  const api = useApi();
  const { session } = useSession();
  const powerEntries = usePowerEntries();
  const wide = useMediaQuery("(min-width: 40rem)");
  if (!session) {
    return null;
  }
  const { user } = session;
  // Only a session ends by signing out: racksail dev signs its developer
  // in on every request, and API tokens are revoked instead.
  const canSignOut = !session.token && (!session.dev || session.expiresAt !== undefined);
  const leave = async () => {
    try {
      await unwrap(api.POST("/api/v1/auth/sign-out"));
      // Nothing of the session should stay in memory.
      page.load("/");
    } catch (error) {
      toast.error(
        intl.formatMessage(messages.userSignOutFailed, { reason: errorMessage(intl, error) }),
      );
    }
  };
  const entries: MenuEntry[] = [
    {
      kind: "label",
      key: "who",
      className: "flex flex-col gap-0.5",
      content: (
        <>
          <span className="truncate font-semibold">{user.name}</span>
          {user.username && user.username !== user.name ? (
            <span className="truncate font-normal text-muted-foreground text-xs">
              {user.username}
            </span>
          ) : null}
          {session.token ? (
            <span className="truncate font-normal text-muted-foreground text-xs">
              {intl.formatMessage(messages.userToken, { name: session.token.name })}
            </span>
          ) : null}
        </>
      ),
    },
    { kind: "separator", key: "who-below" },
    {
      kind: "item",
      key: "profile",
      link: true,
      content: (
        <Link to="/settings/profile">
          <UserRound aria-hidden="true" />
          {intl.formatMessage(messages.userProfile)}
        </Link>
      ),
    },
    {
      kind: "item",
      key: "security",
      link: true,
      content: (
        <Link to="/settings/security">
          <ShieldCheck aria-hidden="true" />
          {intl.formatMessage(messages.userSecurity)}
        </Link>
      ),
    },
    {
      kind: "item",
      key: "tokens",
      link: true,
      content: (
        <Link to="/settings/tokens">
          <KeyRound aria-hidden="true" />
          {intl.formatMessage(messages.userTokens)}
        </Link>
      ),
    },
  ];
  if (!wide && powerEntries.length > 0) {
    entries.push({ kind: "separator", key: "power-above" }, ...powerEntries);
  }
  if (canSignOut) {
    entries.push(
      { kind: "separator", key: "sign-out-above" },
      {
        kind: "item",
        key: "sign-out",
        onSelect: () => void leave(),
        content: (
          <>
            <LogOut aria-hidden="true" />
            {intl.formatMessage(messages.userSignOut)}
          </>
        ),
      },
    );
  }
  // The initials are the button's visible label, so its name starts with
  // them, for those who name a control by what it shows, as speech input
  // does (WCAG 2.5.3).
  const letters = initials(user.name);
  return (
    <DeferredMenu
      tooltip={intl.formatMessage(messages.userMenu)}
      trigger={
        <Button
          variant="ghost"
          size="icon"
          aria-label={
            letters
              ? intl.formatMessage(messages.userMenuForInitials, {
                  initials: letters,
                  name: user.name,
                })
              : intl.formatMessage(messages.userMenuFor, { name: user.name })
          }
        >
          <span
            aria-hidden="true"
            className="flex size-7 items-center justify-center rounded-full bg-primary-subtle font-semibold text-foreground text-xs"
          >
            {letters || <UserRound className="size-4" />}
          </span>
        </Button>
      }
      align="end"
      contentClassName="min-w-56"
      entries={entries}
    />
  );
}
