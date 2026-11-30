import { ClusterScreen } from "../parts";
import { PlacementView } from "./placement";

/** Settings > Multi-server > Placement: where new accounts go, and the settings behind it. */
export default function PlacementSettingsPage() {
  return <ClusterScreen>{() => <PlacementView />}</ClusterScreen>;
}
