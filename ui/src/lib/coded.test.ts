import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { codedText } from "./coded";

describe("a coded message", () => {
  const intl = createIntl({
    locale: "de",
    messages: {
      "error.home.address_family":
        "Der Dienst sollte eine IPv{family}-Adresse nennen und nannte {address}.",
      "error.modules.needs_memory": "es braucht {needs} MB Speicher, hier sind {has} MB",
    },
    onError: () => {},
  });

  it("is said in the person's language, with the values it names", () => {
    expect(
      codedText(intl, {
        code: "home.address_family",
        message: "The address service was asked for an IPv4 address and answered ::1.",
        params: { family: "4", address: "::1" },
      }),
    ).toBe("Der Dienst sollte eine IPv4-Adresse nennen und nannte ::1.");
    expect(
      codedText(intl, {
        code: "modules.needs_memory",
        message: "it needs 4096 MB of memory, this machine has 2048 MB",
        params: { needs: 4096, has: 2048 },
      }),
    ).toBe("es braucht 4096 MB Speicher, hier sind 2048 MB");
  });

  it("stays in English when the catalogs lack its code or the values lack one it names", () => {
    expect(codedText(intl, { code: "home.address_unusable", message: "No usable answer." })).toBe(
      "No usable answer.",
    );
    expect(
      codedText(intl, {
        code: "home.address_family",
        message: "Asked for IPv4, answered ::1.",
        params: { family: "4" },
      }),
    ).toBe("Asked for IPv4, answered ::1.");
  });

  it("is the English it came with when it has no code", () => {
    expect(codedText(intl, { message: "Waiting for the disk." })).toBe("Waiting for the disk.");
    expect(codedText(intl, { code: null, message: null })).toBe("");
  });
});
