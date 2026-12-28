/** Where the edge serves something: at an address, or at a port of the server while there's no name for it. */
export interface Served {
  url?: string | undefined;
  port?: number | undefined;
  /** Where its pages start at that port; / when left out. */
  path?: string | undefined;
}

/**
 * The address that opens what the edge serves, or undefined while it serves
 * nothing. A port is the same at every name and address the server has, so
 * its address starts with the one the person reached the panel at, which
 * leads there from where they are.
 */
export function servedAt(at: Served | null | undefined): string | undefined {
  if (at?.url) {
    return at.url;
  }
  return at?.port ? `https://${window.location.hostname}:${at.port}${at.path || "/"}` : undefined;
}
