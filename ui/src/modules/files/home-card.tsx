import { Link } from "@tanstack/react-router";
import { FolderOpen, KeyRound, SquareTerminal, UsersRound } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { paths } from "./api";
import { FilesMessages } from "./i18n";
import { m } from "./m";

/**
 * Files and terminal on the home screen: where to go to work with an
 * account's files, open a terminal, give someone SFTP access and see who
 * signs in with which keys.
 */
function Shortcuts() {
  const intl = useIntl();
  const allowed = usePermission();
  const links = [
    {
      to: paths.files,
      icon: FolderOpen,
      label: m("files.card.files"),
      permission: "files.file.read",
    },
    {
      to: paths.terminal,
      icon: SquareTerminal,
      label: m("files.card.terminal"),
      permission: "files.shell.terminal",
    },
    {
      to: paths.sftpUsers,
      icon: UsersRound,
      label: m("files.card.sftp"),
      permission: "files.sftp_user.read",
    },
    {
      to: paths.keys,
      icon: KeyRound,
      label: m("files.card.keys"),
      permission: "files.sftp_user.read",
    },
  ].filter((l) => allowed(l.permission));
  return (
    <Card aria-labelledby="files-card" className="h-full">
      <CardHeader>
        <CardTitle id="files-card">{intl.formatMessage(m("files.cards.files"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <ul className="flex flex-col gap-2">
          {links.map((l) => (
            <li key={l.to}>
              <Link to={l.to} className="flex items-center gap-2 text-sm hover:underline">
                <l.icon className="size-4 text-muted-foreground" aria-hidden="true" />
                {intl.formatMessage(l.label)}
              </Link>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  );
}

export default function FilesCard() {
  return (
    <FilesMessages>
      <Shortcuts />
    </FilesMessages>
  );
}
