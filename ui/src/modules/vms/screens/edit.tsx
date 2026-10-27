import { Navigate, useParams } from "@tanstack/react-router";
import { machinePath } from "../api";

/**
 * /vms/machines/<id>/edit: a machine's settings are its screen's Settings
 * tab, where the command bar's and the lists' Edit lead.
 */
export default function EditMachineScreen() {
  const { id } = useParams({ strict: false }) as { id?: string };
  return id ? <Navigate to={machinePath(id)} search={{ tab: "settings" }} replace /> : null;
}
