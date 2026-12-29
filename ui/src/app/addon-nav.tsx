import { addonIcon } from "./addon-icons";
import { type AddonEntry, addonEntryKey, addonScreenPath } from "./addons";
import { NavLink } from "./sidebar";

/**
 * The navigation entries of the add-ons the person may use, after the
 * panel's own. The sidebar loads them, with the icons they name, only when
 * there are some.
 */
export default function AddonNavLinks({
  entries,
  current,
  big,
  onNavigate,
}: {
  entries: readonly AddonEntry[];
  /** The address of the entry that the page is at or under, one of these or another. */
  current: string | undefined;
  big?: boolean | undefined;
  onNavigate?: (() => void) | undefined;
}) {
  return entries.map((entry) => (
    <li key={addonEntryKey(entry)} className="flex">
      <NavLink
        to={addonScreenPath(entry)}
        icon={addonIcon(entry.ui.icon)}
        label={entry.ui.label}
        lit={addonScreenPath(entry) === current}
        big={big}
        onNavigate={onNavigate}
      />
    </li>
  ));
}
