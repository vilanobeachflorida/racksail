import { Workflow } from "lucide-react";
import { defineModule } from "../types";
import { kindNames } from "./links";
import { m } from "./messages";

export default defineModule({
  id: "automations",
  name: m("automations.name"),
  nav: [
    {
      id: "automations",
      label: m("automations.nav.automations"),
      icon: Workflow,
      to: "/",
      order: 10,
      permission: `${kindNames.workflow}.read`,
    },
  ],
  routes: [
    {
      path: "/",
      title: m("automations.title.workflows"),
      screen: () => import("./screens/workflows"),
    },
    { path: "/new", title: m("automations.title.new"), screen: () => import("./screens/editor") },
    {
      path: "/import",
      title: m("automations.title.import"),
      screen: () => import("./screens/import"),
    },
    { path: "/runs", title: m("automations.title.runs"), screen: () => import("./screens/runs") },
    {
      path: "/$workflowId",
      title: m("automations.title.workflow"),
      screen: () => import("./screens/workflow"),
    },
    {
      path: "/$workflowId/edit",
      title: m("automations.title.edit"),
      screen: () => import("./screens/editor"),
    },
    {
      path: "/$workflowId/runs/$runId",
      title: m("automations.title.run"),
      screen: () => import("./screens/run"),
    },
  ],
  homeCards: [
    {
      id: "automations",
      title: m("automations.name"),
      card: () => import("./card"),
      size: "small",
      order: 40,
      permission: `${kindNames.workflow}.read`,
    },
  ],
  rest: () => import("./rest"),
});
