import { ModuleOff } from "@/app/screens/resources/layout";

/**
 * What the module's screens show in place of their own while it is off.
 * It loads only then, with the dialog that turns the module on, so the
 * screens, such as the editor with its code editor, don't load it with
 * them.
 */
export default function FilesOff() {
  return <ModuleOff module="files" />;
}
