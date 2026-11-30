import { createContext, useContext } from "react";

/**
 * Whether a screen shows as a module's settings page, which titles it from
 * its declaration. A screen that is also one of the module's own pages
 * leaves its heading out there, so the page keeps one title.
 */
export const SettingsFrame = createContext(false);

/** Whether this screen shows as a module's settings page, under its title. */
export function useInSettingsFrame(): boolean {
  return useContext(SettingsFrame);
}
