/**
 * Someone the panel sends to sign in on their way to a web interface it
 * guards arrives with #continue= and the panel's route that signs them in
 * there. Once they are signed in here, the panel goes on to it. Nothing
 * else is a place to continue to, so a link can't send people anywhere.
 */
const signInPath = "/api/v1/edge/sign-in";
const storageKey = "racksail.continue";

/** Whether target is the panel's route that signs people in to a web interface it guards. */
export function continuable(target: string, origin: string): boolean {
  if (!target.startsWith(`${signInPath}?`)) {
    return false;
  }
  try {
    const url = new URL(target, origin);
    return url.origin === origin && url.pathname === signInPath;
  } catch {
    return false;
  }
}

/** The browser's storage for this visit, when it keeps one. */
export function visitStorage(): Storage | undefined {
  try {
    return window.sessionStorage;
  } catch {
    return undefined;
  }
}

/**
 * Keeps where the address's #continue= says to go once signed in, for the
 * rest of the visit, and takes it out of the address.
 */
export function rememberContinue(
  location: Pick<Location, "hash" | "pathname" | "search" | "origin">,
  history: Pick<History, "replaceState" | "state">,
  storage: Storage | undefined,
): void {
  const target = new URLSearchParams(location.hash.replace(/^#/, "")).get("continue");
  if (target === null) {
    return;
  }
  history.replaceState(history.state, "", location.pathname + location.search);
  if (!continuable(target, location.origin)) {
    return;
  }
  try {
    storage?.setItem(storageKey, target);
  } catch {
    // Without storage the person stays in the panel once signed in.
  }
}

/** Returns where to go on to once signed in, a single time. */
export function takeContinue(storage: Storage | undefined, origin: string): string | null {
  let target: string | null = null;
  try {
    target = storage?.getItem(storageKey) ?? null;
    storage?.removeItem(storageKey);
  } catch {
    return null;
  }
  return target !== null && continuable(target, origin) ? target : null;
}
