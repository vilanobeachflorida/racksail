import { Link } from "@tanstack/react-router";
import {
  Blocks,
  ChevronRight,
  KeyRound,
  Laptop,
  LogIn,
  Puzzle,
  ShieldCheck,
  Terminal,
  UserRound,
  UsersRound,
} from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { addonIcon } from "../addon-icons";
import { addonEntryKey, addonScreenPath, useAddonEntries } from "../addons";
import { useSession } from "../identity/session";
import { messages } from "../messages";
import { useActiveModules, usePermission } from "../modules";
import { panelMessages, peopleMessages as pm } from "../screens/messages";
import { type OwnSettingsPage, ownSettingsPages } from "./own-pages";

function Entry({
  to,
  icon,
  title,
  description,
}: {
  to: string;
  icon: ReactNode;
  title: string;
  description?: string;
}) {
  return (
    <li>
      <Link
        to={to}
        className="flex items-center gap-3 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
      >
        <span className="flex size-9 shrink-0 items-center justify-center rounded-md bg-muted text-muted-foreground [&_svg]:size-5">
          {icon}
        </span>
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="font-medium">{title}</span>
          {description ? (
            <span className="text-muted-foreground text-sm">{description}</span>
          ) : null}
        </span>
        <ChevronRight
          className="size-4 shrink-0 text-muted-foreground rtl:rotate-180"
          aria-hidden="true"
        />
      </Link>
    </li>
  );
}

/** Every settings page: the panel's own, then each module's, then the add-ons'. */
export default function SettingsIndex() {
  const intl = useIntl();
  const { session } = useSession();
  const modules = useActiveModules();
  const allowed = usePermission();
  const addonPages = useAddonEntries("ui.settings");
  // Settings pages come with a module's rest, as its icon does.
  const withPages = modules
    .map((m) => ({
      module: m,
      Icon: m.icon ?? Blocks,
      pages: (m.settings ?? []).filter((p) => allowed(p.permission)),
    }))
    .filter((m) => m.pages.length > 0);
  const people = [
    {
      to: "/roles",
      icon: <UsersRound aria-hidden="true" />,
      title: messages.routeRoles,
      description: pm.settingsRolesDescription,
      permission: "core.user.read",
    },
    {
      to: "/settings/sign-in",
      icon: <LogIn aria-hidden="true" />,
      title: messages.routeSignIn,
      description: pm.settingsSignInDescription,
      permission: "core.signin_policy.read",
    },
  ].filter((e) => allowed(e.permission));
  const own = (group: OwnSettingsPage["group"]) =>
    ownSettingsPages
      .filter((p) => p.group === group && allowed(p.permission))
      .map((p) => (
        <Entry
          key={p.to}
          to={p.to}
          icon={<p.icon aria-hidden="true" />}
          title={intl.formatMessage(p.title)}
          description={intl.formatMessage(p.teaser, { kept: session ? "account" : "browser" })}
        />
      ));
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-8">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.settingsTitle)}</h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(panelMessages.settingsDescription)}
        </p>
      </div>
      <section className="flex flex-col gap-3" aria-labelledby="settings-you">
        <h2 id="settings-you" className="font-semibold text-lg">
          {intl.formatMessage(pm.settingsYou)}
        </h2>
        <ul className="flex flex-col gap-2">
          <Entry
            to="/settings/profile"
            icon={<UserRound aria-hidden="true" />}
            title={intl.formatMessage(messages.routeProfile)}
            description={intl.formatMessage(pm.settingsProfileDescription)}
          />
          <Entry
            to="/settings/security"
            icon={<ShieldCheck aria-hidden="true" />}
            title={intl.formatMessage(messages.routeSecurity)}
            description={intl.formatMessage(pm.settingsSecurityDescription)}
          />
          <Entry
            to="/settings/sessions"
            icon={<Laptop aria-hidden="true" />}
            title={intl.formatMessage(messages.routeSessions)}
            description={intl.formatMessage(pm.settingsSessionsDescription)}
          />
          <Entry
            to="/settings/tokens"
            icon={<KeyRound aria-hidden="true" />}
            title={intl.formatMessage(messages.routeTokens)}
            description={intl.formatMessage(pm.settingsTokensDescription)}
          />
          <Entry
            to="/settings/ssh-keys"
            icon={<Terminal aria-hidden="true" />}
            title={intl.formatMessage(messages.routeSSHKeys)}
            description={intl.formatMessage(pm.settingsSSHKeysDescription)}
          />
        </ul>
      </section>
      {people.length > 0 ? (
        <section className="flex flex-col gap-3" aria-labelledby="settings-people">
          <h2 id="settings-people" className="font-semibold text-lg">
            {intl.formatMessage(pm.settingsPeople)}
          </h2>
          <ul className="flex flex-col gap-2">
            {people.map((e) => (
              <Entry
                key={e.to}
                to={e.to}
                icon={e.icon}
                title={intl.formatMessage(e.title)}
                description={intl.formatMessage(e.description)}
              />
            ))}
          </ul>
        </section>
      ) : null}
      <section className="flex flex-col gap-3" aria-labelledby="settings-panel">
        <h2 id="settings-panel" className="font-semibold text-lg">
          {intl.formatMessage(panelMessages.settingsPanel)}
        </h2>
        <ul className="flex flex-col gap-2">{own("panel")}</ul>
      </section>
      <section className="flex flex-col gap-3" aria-labelledby="settings-server">
        <h2 id="settings-server" className="font-semibold text-lg">
          {intl.formatMessage(panelMessages.settingsServer)}
        </h2>
        <ul className="flex flex-col gap-2">{own("server")}</ul>
      </section>
      {withPages.map(({ module, Icon, pages }) => (
        <section
          key={module.id}
          className="flex flex-col gap-3"
          aria-labelledby={`settings-${module.id}`}
        >
          <h2
            id={`settings-${module.id}`}
            className="flex items-center gap-2 font-semibold text-lg"
          >
            <Icon className="size-5 text-muted-foreground" aria-hidden="true" />
            {intl.formatMessage(module.name)}
          </h2>
          <ul className="flex flex-col gap-2">
            {pages.map((p) => (
              <Entry
                key={p.id}
                to={`/settings/${module.id}/${p.id}`}
                icon={<Icon aria-hidden="true" />}
                title={intl.formatMessage(p.title)}
                description={p.description ? intl.formatMessage(p.description) : undefined}
              />
            ))}
          </ul>
        </section>
      ))}
      {addonPages.length > 0 ? (
        <section className="flex flex-col gap-3" aria-labelledby="settings-addons">
          <h2 id="settings-addons" className="flex items-center gap-2 font-semibold text-lg">
            <Puzzle className="size-5 text-muted-foreground" aria-hidden="true" />
            {intl.formatMessage(panelMessages.addonsHeading)}
          </h2>
          <ul className="flex flex-col gap-2">
            {addonPages.map((entry) => {
              const Icon = addonIcon(entry.ui.icon);
              return (
                <Entry
                  key={addonEntryKey(entry)}
                  to={addonScreenPath(entry)}
                  icon={<Icon aria-hidden="true" />}
                  title={entry.ui.label}
                  description={intl.formatMessage(messages.addonsFrom, { addon: entry.label })}
                />
              );
            })}
          </ul>
        </section>
      ) : null}
    </div>
  );
}
