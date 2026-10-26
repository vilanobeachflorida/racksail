/*
 * What the module's entry file needs, kept apart from the screens' code so
 * the entry, which loads with the shell, stays small.
 */

/** The module's kinds, by what they are. */
export const kindNames = {
  share: "shares.share",
  user: "shares.user",
  group: "shares.group",
} as const;

/** Where the module's screens are. */
export const paths = {
  shares: "/shares",
  newShare: "/shares/shares/new",
  share: (id: string) => `/shares/shares/${encodeURIComponent(id)}`,
  editShare: (id: string) => `/shares/shares/${encodeURIComponent(id)}/edit`,
  users: "/shares/users",
  /** The generic screens of share groups. */
  groups: "/shares/groups",
  settings: "/settings/shares/general",
} as const;
