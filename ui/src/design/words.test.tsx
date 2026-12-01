import { render } from "@testing-library/react";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { joinDetails } from "./words";

describe("what is known of something", () => {
  const intl = createIntl({ locale: "en", messages: {}, onError: () => {} });

  it("is one detail after another, leaving out those not known", () => {
    expect(joinDetails(intl, ["Ann", undefined, "", false, "3 minutes", null, "abc123"])).toBe(
      "Ann · 3 minutes · abc123",
    );
    expect(joinDetails(intl, ["Ann"])).toBe("Ann");
    expect(joinDetails(intl, [undefined, ""])).toBe("");
  });

  it("is in the words of the person's language", () => {
    const french = createIntl({
      locale: "fr",
      messages: { "design.joinedDetails": "{first}, {then}" },
      onError: () => {},
    });
    expect(joinDetails(french, ["S3", "eu-west", "daily"])).toBe("S3, eu-west, daily");
  });

  it("keeps a detail that is an element as it is", () => {
    const { container } = render(
      <p>
        {joinDetails(intl, [
          "S3",
          <code key="where" translate="no">
            s3:backups
          </code>,
        ])}
      </p>,
    );
    expect(container.textContent).toBe("S3 · s3:backups");
    expect(container.querySelector("code[translate='no']")?.textContent).toBe("s3:backups");
  });
});
