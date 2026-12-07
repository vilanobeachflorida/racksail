import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useKindLabels } from "@/app/screens/resources/labels";
import type { ReviewDialogProps } from "./components";

/**
 * The change dialog with the kinds' and resources' names, which
 * ReviewDialog in components.tsx loads.
 */
export default function ReviewDialog(props: ReviewDialogProps) {
  const labels = useKindLabels();
  return <ChangeDialog {...props} kindLabel={labels.kind} resourceName={labels.resourceName} />;
}
