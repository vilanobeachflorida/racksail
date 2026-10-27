/*
 * Names the module's registry entry shares with its screens, kept apart
 * from the API calls so the entry, which loads with the shell, stays small.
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
