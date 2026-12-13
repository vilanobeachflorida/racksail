import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "@/test/render";
import { Field } from "./ui/field";
import { Form } from "./ui/form";
import { Input } from "./ui/input";

/** A form with a field the browser checks and one the screen checks itself. */
function Signup({
  onSubmit,
  problems,
}: {
  onSubmit: () => void;
  problems?: Record<string, string>;
}) {
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  return (
    <Form
      problems={problems}
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      <Field label="Name" check={/^[a-z]+$/.test(name) ? undefined : "Use lowercase letters."}>
        <Input value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Email" error={problems?.email}>
        <Input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
      </Field>
      <button type="submit">Send</button>
    </Form>
  );
}

describe("Form", () => {
  it("holds back a form with problems, says how many and takes focus to the first", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    renderWithProviders(<Signup onSubmit={onSubmit} />);
    // Nothing shows before people leave a field or send the form.
    expect(screen.queryByRole("alert")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(onSubmit).not.toHaveBeenCalled();
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    // The browser's check, in the panel's words, under its field.
    expect(screen.getByText("Fill in this field.")).toBeInTheDocument();
    expect(screen.getByText("Use lowercase letters.")).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveFocus();
    expect(screen.getByLabelText("Name")).toHaveAttribute("aria-invalid", "true");

    await user.type(screen.getByLabelText("Name"), "ada");
    expect(screen.queryByText("Use lowercase letters.")).toBeNull();
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Email"), "ada");
    expect(
      screen.getByText("Enter an email address, such as name@example.com."),
    ).toBeInTheDocument();
    await user.type(screen.getByLabelText("Email"), "@example.com");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  it("checks a field as people leave it", async () => {
    const user = userEvent.setup();
    renderWithProviders(<Signup onSubmit={() => {}} />);
    await user.click(screen.getByLabelText("Name"));
    await user.click(screen.getByLabelText("Email"));
    expect(screen.getByText("Use lowercase letters.")).toBeInTheDocument();
    expect(screen.queryByText("Fill in this field.")).toBeNull();
    await user.tab();
    expect(screen.getByText("Fill in this field.")).toBeInTheDocument();
    // No summary until the form is sent.
    expect(screen.queryByText(/need attention/)).toBeNull();
  });

  it("takes focus to the first of the server's reasons when they arrive", () => {
    const { rerender } = renderWithProviders(<Signup onSubmit={() => {}} />);
    expect(screen.getByLabelText("Email")).not.toHaveFocus();
    rerender(<Signup onSubmit={() => {}} problems={{ email: "Someone uses this address." }} />);
    expect(screen.getByText("Someone uses this address.")).toBeInTheDocument();
    expect(screen.getByLabelText("Email")).toHaveFocus();
  });
});
