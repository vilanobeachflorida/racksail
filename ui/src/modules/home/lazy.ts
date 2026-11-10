import type { LazyComponent } from "../types";

// The module's screens and its home card load through this small file.
// What the shell loads before it renders then names only this file, while
// the list of files each of them needs is here, loaded the first time one
// of them opens. The rest, which loads after the first screen, names its
// own parts.

/** The screens and the home card. */
export const pages = {
  overview: () => import("./overview"),
  sensors: () => import("./sensors"),
  signIn: () => import("./sign-in"),
  confirm: () => import("./confirm"),
  card: () => import("./home-card"),
} satisfies Record<string, LazyComponent>;
