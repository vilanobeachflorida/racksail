import { createHmac } from "node:crypto";

/** Decodes the base32 an authenticator app's secret is written in. */
export function base32(text: string): Buffer {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const c of text.replace(/[\s=]/g, "").toUpperCase()) {
    const value = alphabet.indexOf(c);
    if (value < 0) {
      throw new Error(`${c} isn't base32`);
    }
    bits += value.toString(2).padStart(5, "0");
  }
  const bytes: number[] = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) {
    bytes.push(Number.parseInt(bits.slice(i, i + 8), 2));
  }
  return Buffer.from(bytes);
}

/** The six-digit code of RFC 6238 for a secret and a 30-second time step. */
export function totp(secret: string, step: number): string {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const mac = createHmac("sha1", base32(secret)).update(counter).digest();
  const offset = (mac[mac.length - 1] ?? 0) & 0xf;
  const value = mac.readUInt32BE(offset) & 0x7fffffff;
  return String(value % 1_000_000).padStart(6, "0");
}

/**
 * Codes an authenticator app shows, each once: the panel takes a code for
 * one time step only once, so the next waits for a step not used yet.
 */
export class Authenticator {
  readonly secret: string;
  private last = -1;

  constructor(secret: string) {
    this.secret = secret;
  }

  /** The current code, after waiting for the next time step if this one was used. */
  async code(now: () => number = Date.now): Promise<string> {
    let step = Math.floor(now() / 30_000);
    if (step <= this.last) {
      await new Promise((resolve) => setTimeout(resolve, (this.last + 1) * 30_000 - now() + 500));
      step = Math.floor(now() / 30_000);
    }
    this.last = step;
    return totp(this.secret, step);
  }
}
