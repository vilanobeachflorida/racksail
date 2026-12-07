import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "@/test/render";
import { Sparkline } from "./sparkline";
import { TimeSeries } from "./time-series";
import { readChartColors, withAlpha } from "./uplot";
import { valueAxis } from "./value-axis";

const start = Date.UTC(2026, 9, 15, 12, 0);
const times = [0, 1, 2, 3].map((i) => start + i * 60_000);

// Percentages from 0 to 100, as the monitoring charts show them.
const percent = (digits: number) => {
  const format = new Intl.NumberFormat("en-US", {
    style: "percent",
    maximumFractionDigits: digits,
  });
  return (value: number) => format.format(value / 100);
};

describe("chart colors", () => {
  it("come from the theme's tokens", () => {
    const el = document.createElement("div");
    el.style.setProperty("--rs-chart1", "#1F6FEB");
    el.style.setProperty("--rs-chart2", "#D97706");
    el.style.setProperty("--rs-text", "#0F172A");
    el.style.setProperty("--rs-danger", "#B91C1C");
    document.body.append(el);
    const colors = readChartColors(el);
    expect(colors.series).toEqual(["#1F6FEB", "#D97706"]);
    expect(colors.text).toBe("#0F172A");
    expect(colors.danger).toBe("#B91C1C");
    el.remove();
  });

  it("fall back to the accent without chart tokens", () => {
    const el = document.createElement("div");
    el.style.setProperty("--rs-accent", "#007CFD");
    document.body.append(el);
    expect(readChartColors(el).series).toEqual(["#007CFD"]);
    el.remove();
  });

  it("take an alpha for fills", () => {
    expect(withAlpha("#007CFD", 0.12)).toBe("#007CFD1f");
    expect(withAlpha("#007CFD", 2)).toBe("#007CFDff");
    expect(withAlpha("currentColor", 0.5)).toBe("currentColor");
  });
});

describe("the time series chart", () => {
  it("names itself and its series, and has the same data as a table", async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <TimeSeries
        title="Requests per minute"
        times={times}
        series={[
          { label: "example.com", values: [120, 140, null, 90] },
          { label: "shop.example.org", values: [30, 35, 40, 38] },
        ]}
        format={(v) => `${v} req`}
      />,
    );
    const figure = screen.getByRole("figure", { name: "Requests per minute" });
    const legend = within(figure).getByRole("list", { name: "Series" });
    expect(
      within(legend)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["example.com", "shop.example.org"]);
    await waitFor(() => expect(figure.querySelector(".uplot")).not.toBeNull());

    await user.click(within(figure).getByRole("button", { name: "Show the data as a table" }));
    const table = within(figure).getByRole("table", { name: "Requests per minute" });
    const rows = within(table).getAllByRole("row");
    expect(rows).toHaveLength(5);
    expect(
      within(rows[0] as HTMLElement)
        .getAllByRole("columnheader")
        .map((h) => h.textContent),
    ).toEqual(["Time", "example.com", "shop.example.org"]);
    expect(
      within(rows[3] as HTMLElement)
        .getAllByRole("cell")
        .slice(1)
        .map((c) => c.textContent),
    ).toEqual(["No data", "40 req"]);
  });

  it("marks a nearly flat line's values from zero, each reading differently", async () => {
    // The canvas draws the axes' words; this one keeps them.
    const drawn: string[] = [];
    const context = new Proxy(
      {},
      {
        get: (_target, key) => {
          if (key === "fillText") {
            return (text: string) => drawn.push(text);
          }
          if (key === "measureText") {
            return () => ({ width: 10 });
          }
          if (key === "canvas") {
            return document.createElement("canvas");
          }
          return () => {};
        },
        set: () => true,
      },
    );
    const canvas = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(
        (() => context) as unknown as typeof HTMLCanvasElement.prototype.getContext,
      );
    renderWithProviders(
      <TimeSeries
        title="CPU"
        times={times}
        series={[{ label: "CPU", values: [1.41, 1.42, 1.4, 1.43] }]}
        format={percent(1)}
      />,
    );
    const marks = () => [...new Set(drawn.filter((text) => text.endsWith("%")))];
    await waitFor(() => expect(marks()).not.toEqual([]));
    // Fitted to the values, the marks were 0.01 apart and all read 1.4%.
    expect(marks()).toEqual(["0%", "0.5%", "1%", "1.5%"]);
    canvas.mockRestore();
  });

  it("leaves the legend out for a single series, which the title names", () => {
    renderWithProviders(
      <TimeSeries title="CPU" times={times} series={[{ label: "CPU", values: [1, 2, 3, 4] }]} />,
    );
    expect(screen.queryByRole("list", { name: "Series" })).not.toBeInTheDocument();
  });

  it("moves an event's flag when new data moves the time axis", async () => {
    // jsdom lays nothing out, so the plotting area gets the width uPlot
    // gives it.
    const width = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockImplementation(function (this: HTMLElement) {
        return this.classList.contains("u-over") ? Number.parseFloat(this.style.width) || 0 : 0;
      });
    // The same events as data arrives, as a live chart keeps them.
    const events = [{ time: times[2] as number, label: "Deployed" }];
    const series = (values: number[]) => [{ label: "Load", values }];
    const { rerender } = renderWithProviders(
      <TimeSeries title="Load" times={times} series={series([1, 2, 3, 4])} events={events} />,
    );
    const flag = () => screen.getByRole("button", { name: /Deployed$/ });
    await waitFor(() => expect(flag().style.left).not.toBe(""));
    const before = Number.parseFloat(flag().style.left);
    // A minute later the chart starts a minute later, so the event sits
    // further left, with nothing else happening on the page.
    const later = times.map((t) => t + 60_000);
    rerender(
      <TimeSeries title="Load" times={later} series={series([2, 3, 4, 5])} events={events} />,
    );
    await waitFor(() => expect(Number.parseFloat(flag().style.left)).toBeLessThan(before));
    width.mockRestore();
  });

  it("gives events too close to tell apart one flag, big enough to point at", async () => {
    const width = vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockImplementation(function (this: HTMLElement) {
        return this.classList.contains("u-over") ? Number.parseFloat(this.style.width) || 0 : 0;
      });
    const deployed = times[1] as number;
    renderWithProviders(
      <TimeSeries
        title="Load"
        times={times}
        series={[{ label: "Load", values: [1, 2, 3, 4] }]}
        events={[
          { time: deployed, label: "Deployed" },
          { time: deployed + 1_000, label: "Restarted", severity: "error" },
          { time: deployed + 2_000, label: "Scaled", severity: "warning" },
          { time: times[3] as number, label: "Backed up" },
        ]}
      />,
    );
    const together = await screen.findByRole("button", {
      name: /^3 events: .*Deployed.*Restarted.*Scaled$/,
    });
    const alone = screen.getByRole("button", { name: /Backed up$/ });
    expect(
      screen.getAllByRole("button", { name: /Deployed|Restarted|Scaled|Backed up/ }),
    ).toHaveLength(2);
    // The worst of them colors the flag they share.
    expect(together).toHaveClass("border-danger");
    expect(alone).toHaveClass("border-info");
    for (const flag of [together, alone]) {
      expect(flag).toHaveClass("size-[max(1.5rem,24px)]");
    }
    expect(
      Number.parseFloat(alone.style.left) - Number.parseFloat(together.style.left),
    ).toBeGreaterThanOrEqual(28);
    width.mockRestore();
  });

  it("keeps each series' color when others are filtered out", async () => {
    const root = document.documentElement;
    const palette = ["#007CFD", "#E2622C", "#139A6B"];
    palette.forEach((c, i) => {
      root.style.setProperty(`--rs-chart${i + 1}`, c);
    });
    const swatch = (label: string) =>
      (
        within(screen.getByRole("list", { name: "Series" })).getByText(label)
          .firstElementChild as HTMLElement
      ).style.backgroundColor;
    const all = [
      { label: "web1", values: [1, 2, 3, 4], color: 0 },
      { label: "web2", values: [2, 3, 4, 5], color: 1 },
      { label: "web3", values: [3, 4, 5, 6], color: 2 },
    ];
    const { rerender } = renderWithProviders(
      <TimeSeries title="Load" times={times} series={all} />,
    );
    await waitFor(() => expect(swatch("web3")).toBe("rgb(19, 154, 107)"));
    rerender(
      <TimeSeries
        title="Load"
        times={times}
        series={[all[0], all[2]].filter((s) => s !== undefined)}
      />,
    );
    expect(swatch("web3")).toBe("rgb(19, 154, 107)");
    palette.forEach((_, i) => {
      root.style.removeProperty(`--rs-chart${i + 1}`);
    });
  });
});

describe("the value axis", () => {
  it("runs from zero to a round number above a nearly flat line", () => {
    const axis = valueAxis(1.4, 1.43, percent(1), 6);
    expect(axis).toEqual({ min: 0, max: 1.5, marks: [0, 0.5, 1, 1.5] });
    expect(axis.marks.map(percent(1))).toEqual(["0%", "0.5%", "1%", "1.5%"]);
  });

  it("puts marks further apart when closer ones would read the same", () => {
    // Whole percentages read 0.5% and 1% both as 1%.
    expect(valueAxis(1.4, 1.43, percent(0), 6)).toEqual({ min: 0, max: 2, marks: [0, 1, 2] });
    // Compact numbers with one decimal read 0.02 and 0.04 as 0.
    const compact = new Intl.NumberFormat("en-US", {
      notation: "compact",
      maximumFractionDigits: 1,
    });
    const axis = valueAxis(0.01, 0.09, (v) => compact.format(v), 6);
    expect(new Set(axis.marks.map((v) => compact.format(v))).size).toBe(axis.marks.length);
    expect(axis.max).toBeGreaterThanOrEqual(0.09);
  });

  it("marks as many values as there's room for, and no more", () => {
    expect(valueAxis(0, 97, String, 6).marks).toEqual([0, 20, 40, 60, 80, 100]);
    expect(valueAxis(0, 97, String, 3).marks).toEqual([0, 50, 100]);
    expect(valueAxis(0, 97, String, 11).marks).toEqual([
      0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100,
    ]);
  });

  it("goes below zero for values that do, and marks zero", () => {
    expect(valueAxis(-30, 70, String, 6)).toEqual({
      min: -50,
      max: 75,
      marks: [-50, -25, 0, 25, 50, 75],
    });
    expect(valueAxis(-8, -2, String, 6)).toEqual({ min: -8, max: 0, marks: [-8, -6, -4, -2, 0] });
  });

  it("marks exact decimals", () => {
    expect(valueAxis(0.05, 0.7, String, 8).marks).toEqual([0, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7]);
    expect(valueAxis(0, 3e-7, String, 4).marks).toEqual([0, 1e-7, 2e-7, 3e-7]);
  });

  it("gives a line at zero an axis", () => {
    expect(valueAxis(0, 0, String, 6)).toEqual({
      min: 0,
      max: 1,
      marks: [0, 0.2, 0.4, 0.6, 0.8, 1],
    });
  });

  it("gives the same axis again for the range it gave", () => {
    const formats = [percent(0), percent(1), String];
    const ranges = [
      [1.4, 1.43],
      [0, 97],
      [-30, 70],
      [0.05, 0.7],
      [12_345, 67_890],
      [3e-7, 4e-7],
    ] as const;
    for (const format of formats) {
      for (const [low, high] of ranges) {
        const axis = valueAxis(low, high, format, 6);
        expect(valueAxis(axis.min, axis.max, format, 6)).toEqual(axis);
      }
    }
  });

  it("keeps the marks it can when every value reads the same", () => {
    expect(valueAxis(0, 10, () => "-", 6)).toEqual({
      min: 0,
      max: 10,
      marks: [0, 2, 4, 6, 8, 10],
    });
  });
});

describe("the sparkline", () => {
  it("is an image described by its label", async () => {
    renderWithProviders(<Sparkline label="CPU, 23% now" values={[10, 30, null, 23]} />);
    const img = screen.getByRole("img", { name: "CPU, 23% now" });
    await waitFor(() => expect(img.querySelector(".uplot")).not.toBeNull());
  });
});
