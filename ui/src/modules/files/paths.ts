/*
 * Names the module's rest shares with its screens, kept apart from the API
 * calls so the rest, which loads right after the first screen, stays small.
 */

/** The module's kinds by name. */
export const kindNames = {
  sftpUser: "files.sftp_user",
  shell: "files.shell",
} as const;

/** The paths of the module's screens. */
export const paths = {
  files: "/files",
  edit: "/files/edit",
  terminal: "/files/terminal",
  sftpUsers: "/files/sftp-users",
  keys: "/files/ssh-keys",
  sessions: "/files/sessions",
} as const;
