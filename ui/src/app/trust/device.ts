/** The devices, and the one browser, that each trust a certificate in their own way. */
export const devices = ["mac", "iphone", "windows", "android", "linux", "firefox"] as const;

export type Device = (typeof devices)[number];

/** The device this browser is on, as far as adding a certificate goes. */
export function thisDevice(
  nav: Pick<Navigator, "userAgent" | "maxTouchPoints"> = navigator,
): Device {
  const agent = nav.userAgent;
  if (/Android/.test(agent)) {
    return "android";
  }
  // An iPad says it's a Mac, though no Mac has a touch screen.
  if (/iPhone|iPad|iPod/.test(agent) || (/Mac/.test(agent) && nav.maxTouchPoints > 1)) {
    return "iphone";
  }
  // Firefox takes the file itself rather than saving it.
  if (/Firefox\//.test(agent)) {
    return "firefox";
  }
  if (/Mac/.test(agent)) {
    return "mac";
  }
  return /Windows/.test(agent) ? "windows" : "linux";
}

// The names that lead somewhere on private networks only, as in
// internal/ownca.
const privateName =
  /(^|\.)(localhost|local|home\.arpa|internal|test|lan|home|localdomain|intranet|private|corp|fritz\.box)$/;

/**
 * Whether a browser may well warn about the page it is at: no public
 * authority certifies an address on a private network, or a name only that
 * network knows. A page can't tell whether its browser did.
 */
export function mayWarn(
  { protocol, hostname }: Pick<Location, "protocol" | "hostname"> = window.location,
): boolean {
  const address = hostname.startsWith("[") || /^\d+(\.\d+){3}$/.test(hostname);
  return (
    protocol === "https:" && (address || !hostname.includes(".") || privateName.test(hostname))
  );
}
