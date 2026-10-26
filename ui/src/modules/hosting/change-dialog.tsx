import {
  type ChangeDialogProps,
  ChangeDialog as PanelChangeDialog,
} from "@/app/screens/changes/dialog";
import { useKindLabels } from "@/app/screens/resources/labels";

/**
 * The panel's change dialog, which names the kinds and resources a change
 * touches in the person's language rather than by their kind's name.
 */
export function ChangeDialog(props: ChangeDialogProps) {
  const labels = useKindLabels();
  return (
    <PanelChangeDialog kindLabel={labels.kind} resourceName={labels.resourceName} {...props} />
  );
}
