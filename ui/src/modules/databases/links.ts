import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { servedAt } from "@/lib/served";

/*
 * What the module's entry file needs, kept apart from the screens' code so
 * the entry, which loads with the shell, stays small.
 */

export type AdminerLink = Schemas["DatabasesAdminerLink"];

/** The module's kinds, by what they are. */
export const kindNames = {
  server: "databases.server",
  database: "databases.database",
  user: "databases.user",
  adminer: "databases.adminer",
} as const;

/** Where the generic screens of the module's kinds are. */
export const paths = {
  servers: "/databases/servers",
  databases: "/databases/databases",
  users: "/databases/users",
  /** The module's own screen for a new database, which an account's people can use. */
  newDatabase: "/databases/new",
  server: (id: string) => `/databases/servers/${encodeURIComponent(id)}`,
  database: (id: string) => `/databases/databases/${encodeURIComponent(id)}`,
  user: (id: string) => `/databases/users/${encodeURIComponent(id)}`,
} as const;

/** The label a capability marks what it made for another resource with, such as a site's database. */
export const ownerLabel = "racksail.com/owner";

/**
 * Opens a database in Adminer in a new tab, signed in as the user given or
 * one with all access to it. The tab opens first, while the person's click
 * still lets it, and goes to the one-time link once the panel has made it.
 */
export async function openInAdminer(
  api: ApiClient,
  id: string,
  user?: string,
): Promise<AdminerLink> {
  const tab = window.open("", "_blank");
  try {
    const link = await unwrap(
      api.POST("/api/v1/databases/databases/{id}/adminer", {
        params: { path: { id } },
        body: user ? { user } : {},
      }),
    );
    const url = servedAt(link);
    if (tab && url) {
      tab.opener = null;
      tab.location.href = url;
    } else {
      tab?.close();
    }
    return link;
  } catch (error) {
    tab?.close();
    throw error;
  }
}
