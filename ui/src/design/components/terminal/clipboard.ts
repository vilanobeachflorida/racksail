/** The most a program in a terminal copies at once, in characters. */
const most = 1_000_000;

/**
 * What a program in a terminal asks to be copied to the clipboard, from the
 * escape sequence for it (OSC 52), whose text is in Base64; null when it
 * asks to read the clipboard, which no program may, or for what isn't text.
 */
export function copiedText(data: string): string | null {
  const encoded = data.slice(data.indexOf(";") + 1).trim();
  if (encoded === "" || encoded === "?" || encoded.length > most * 1.4) {
    return null;
  }
  try {
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes).slice(0, most) || null;
  } catch {
    return null;
  }
}
