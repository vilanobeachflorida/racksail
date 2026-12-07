import { FileUp, History, Pencil, Play, Plus, Workflow } from "lucide-react";
import { defineRest } from "../types";
import { kindNames } from "./kinds";
import { m } from "./messages";
import { paths } from "./paths";

export default defineRest({
  description: m("automations.description"),
  icon: Workflow,
  settings: [
    {
      id: "general",
      title: m("automations.settings.title"),
      description: m("automations.settings.description"),
      page: () => import("./screens/settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "new-automation",
      label: m("automations.command.new"),
      icon: Plus,
      keywords: ["workflow", "schedule", "cron", "webhook", "trigger"],
      permission: `${kindNames.workflow}.create`,
      start: true,
      run: ({ navigate }) => navigate(paths.newWorkflow),
    },
    {
      id: "import-automation",
      label: m("automations.command.import"),
      icon: FileUp,
      keywords: ["workflow", "yaml"],
      permission: `${kindNames.workflow}.create`,
      start: true,
      run: ({ navigate }) => navigate(paths.importWorkflow),
    },
    {
      id: "automations",
      label: m("automations.command.automations"),
      icon: Workflow,
      keywords: ["workflows", "automate"],
      permission: `${kindNames.workflow}.read`,
      run: ({ navigate }) => navigate(paths.workflows),
    },
    {
      id: "runs",
      label: m("automations.command.runs"),
      icon: History,
      keywords: ["workflow runs", "approvals", "logs"],
      permission: `${kindNames.workflow}.read`,
      run: ({ navigate }) => navigate(paths.runs),
    },
  ],
  resourceCommands: [
    {
      id: "run",
      kinds: [kindNames.workflow],
      label: m("automations.command.run"),
      icon: Play,
      keywords: ["start", "trigger"],
      permission: `${kindNames.workflow}.run`,
      run: ({ navigate, resource }) => navigate(paths.workflow(resource.id)),
    },
    {
      id: "edit",
      kinds: [kindNames.workflow],
      label: m("automations.command.edit"),
      icon: Pencil,
      permission: `${kindNames.workflow}.update`,
      run: ({ navigate, resource }) => navigate(paths.editWorkflow(resource.id)),
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("automations.hint.module"),
      examples: [m("automations.hint.module.example1"), m("automations.hint.module.example2")],
    },
    {
      id: "workflow",
      kind: kindNames.workflow,
      description: m("automations.hint.workflow"),
      examples: [m("automations.hint.workflow.example1"), m("automations.hint.workflow.example2")],
    },
    {
      id: "run",
      kind: kindNames.workflow,
      action: "run",
      description: m("automations.hint.run"),
      examples: [m("automations.hint.run.example1")],
      permission: `${kindNames.workflow}.run`,
    },
    {
      id: "approve",
      kind: kindNames.workflow,
      action: "approve",
      description: m("automations.hint.approve"),
      examples: [m("automations.hint.approve.example1")],
      permission: `${kindNames.workflow}.approve`,
    },
  ],
});
