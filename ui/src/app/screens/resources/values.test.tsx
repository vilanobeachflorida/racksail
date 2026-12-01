import { screen } from "@testing-library/react";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import screens from "@/app/screens/messages/en.json";
import { shellMessages } from "@/lib/i18n";
import { renderWithProviders } from "@/test/render";
import { type Kind, resourceSubtitle, resourceTitle } from "./kinds";
import { ColumnValue } from "./values";

const messages = { ...shellMessages, ...screens };

describe("a resource's name", () => {
  const kind = {
    name: "databases.server",
    ui: { titleField: "name", subtitleField: "engine" },
  } as unknown as Kind;
  const intl = createIntl({
    locale: "en",
    messages: { "databases.kinds.server.values.engine.mariadb": "MariaDB" },
  });
  const server = { id: "dbsv_01", spec: { name: "main", engine: "mariadb" } };

  it("names a field's choice in the catalogs' words", () => {
    expect(resourceTitle(kind, server, intl)).toBe("main");
    expect(resourceSubtitle(kind, server, intl)).toBe("MariaDB");
  });

  it("shows a value the catalogs don't name as it is", () => {
    const other = { ...server, spec: { name: "cache", engine: "valkey" } };
    expect(resourceSubtitle(kind, other, intl)).toBe("valkey");
    expect(resourceSubtitle(kind, server)).toBe("mariadb");
    expect(resourceTitle(kind, { ...server, spec: {} }, intl)).toBe("dbsv_01");
  });
});

describe("a list's cell", () => {
  it("says yes or no for a switch, whatever the column's format", () => {
    renderWithProviders(
      <>
        <ColumnValue value={false} format="badge" kinds={[]} />
        <ColumnValue value={true} format={undefined} kinds={[]} />
      </>,
      { messages },
    );
    expect(screen.getByText("No")).toBeInTheDocument();
    expect(screen.getByText("Yes")).toBeInTheDocument();
    expect(screen.queryByText("false")).not.toBeInTheDocument();
  });

  it("names a list's objects by their names", () => {
    renderWithProviders(
      <ColumnValue
        value={[
          { name: "ns1.example.net", addresses: ["192.0.2.10"] },
          { name: "ns2.example.net" },
        ]}
        format={undefined}
        kinds={[]}
      />,
      { messages },
    );
    expect(screen.getByText("ns1.example.net, ns2.example.net")).toBeInTheDocument();
  });

  it("shows objects without a name as JSON, which isn't for translating", () => {
    renderWithProviders(<ColumnValue value={[{ weight: 2 }]} format={undefined} kinds={[]} />, {
      messages,
    });
    const code = screen.getByText('{"weight":2}');
    expect(code.tagName).toBe("CODE");
    expect(code).toHaveAttribute("translate", "no");
  });
});
