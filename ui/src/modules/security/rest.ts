import { FileCheck, Plus, ShieldAlert, ShieldCheck } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./ids";
import { tab } from "./lazy";

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineRest({
  description: m("security.description"),
  icon: ShieldCheck,
  settings: [
    {
      id: "general",
      title: m("security.settings.title"),
      description: m("security.settings.description"),
      page: () => import("./settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "findings",
      label: m("security.command.findings"),
      icon: ShieldAlert,
      keywords: ["malware", "web shell", "virus", "clamav", "infected", "hacked"],
      permission: "security.finding.read",
      run: go("/security/findings"),
    },
    {
      id: "scan",
      label: m("security.command.scan"),
      icon: Plus,
      keywords: ["scan", "malware", "antivirus", "web shell", "clamav", "schedule"],
      permission: "security.scan.create",
      start: true,
      run: go("/security/scans/new"),
    },
    {
      id: "quarantine",
      label: m("security.command.quarantine"),
      icon: ShieldCheck,
      keywords: ["quarantine", "restore", "infected files"],
      permission: "security.quarantine.read",
      run: go("/security/quarantine"),
    },
    {
      id: "integrity",
      label: m("security.command.integrity"),
      icon: FileCheck,
      keywords: ["integrity", "tripwire", "aide", "system files", "baseline", "changed files"],
      permission: "security.integrity.read",
      run: go("/security/changes"),
    },
  ],
  tabs: [
    {
      id: "findings",
      kinds: ["web.site", "core.account"],
      title: m("security.tab"),
      tab,
      order: 70,
      permission: "security.finding.read",
    },
  ],
  resourceCommands: [
    {
      id: "site-findings",
      kinds: ["web.site"],
      label: m("security.command.siteFindings"),
      icon: ShieldAlert,
      keywords: ["malware", "web shell", "virus", "hacked", "scan"],
      permission: "security.finding.read",
      run: ({ navigate, resource }) => navigate(`/web/sites/${resource.id}?tab=security.findings`),
    },
  ],
  inbox: [
    {
      codes: ["web_shell_found", "malware_found", "more_findings"],
      actions: () => [
        {
          id: "findings",
          label: m("security.inbox.findings"),
          icon: ShieldAlert,
          permission: "security.finding.read",
          run: go("/security/findings"),
        },
      ],
    },
    {
      codes: ["scan_failed", "scan_waiting"],
      actions: () => [{ id: "open", label: m("security.inbox.open"), run: go("/security") }],
    },
    {
      codes: ["integrity_changed", "integrity_rekeyed"],
      actions: () => [
        {
          id: "changes",
          label: m("security.inbox.changes"),
          icon: FileCheck,
          permission: "security.integrity.read",
          run: go("/security/changes"),
        },
      ],
    },
    {
      codes: ["signatures_outdated"],
      actions: () => [{ id: "open", label: m("security.inbox.open"), run: go("/security") }],
    },
  ],
  assistantHints: [
    {
      id: "scans",
      kind: "security.scan",
      description: m("security.hint.scan"),
      examples: [m("security.hint.scan.example")],
      permission: "security.scan.read",
    },
    {
      id: "integrity",
      kind: "security.integrity",
      description: m("security.hint.integrity"),
      examples: [m("security.hint.integrity.example")],
      permission: "security.integrity.read",
    },
  ],
});
