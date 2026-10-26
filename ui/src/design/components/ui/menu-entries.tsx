import type { LoadedMenuProps, MenuEntry } from "./deferred-menu";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "./menu";
import { Tooltip } from "./tooltip";

function Entry({ entry }: { entry: MenuEntry }) {
  switch (entry.kind) {
    case "label":
      return <DropdownMenuLabel className={entry.className}>{entry.content}</DropdownMenuLabel>;
    case "separator":
      return <DropdownMenuSeparator />;
    case "radio":
      return (
        <DropdownMenuRadioGroup value={entry.value} onValueChange={entry.onValueChange}>
          {entry.options.map((o) => (
            <DropdownMenuRadioItem key={o.value} value={o.value}>
              {o.content}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      );
    case "item":
      return (
        <DropdownMenuItem
          asChild={entry.link}
          destructive={entry.destructive}
          {...(entry.onSelect ? { onSelect: entry.onSelect } : {})}
        >
          {entry.content}
        </DropdownMenuItem>
      );
  }
}

/**
 * A deferred menu once its code has loaded and its button was pressed: the
 * dropdown menu itself, open, with its button where the stand-in was.
 */
export default function LoadedMenu({
  trigger,
  tooltip,
  entries,
  align,
  contentClassName,
}: LoadedMenuProps) {
  const button = <DropdownMenuTrigger asChild>{trigger}</DropdownMenuTrigger>;
  return (
    <DropdownMenu defaultOpen>
      {tooltip ? <Tooltip content={tooltip}>{button}</Tooltip> : button}
      <DropdownMenuContent align={align} className={contentClassName}>
        {entries.map((entry) => (
          <Entry key={entry.key} entry={entry} />
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
