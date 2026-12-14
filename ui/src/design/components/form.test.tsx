import { useMutation } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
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

/** A form the screen empties once it's sent, as forms that add something do. */
function AddKey({ onSubmit }: { onSubmit: (key: string) => void }) {
  const [name, setName] = useState("");
  const [key, setKey] = useState("");
  return (
    <Form
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit(key);
        setName("");
        setKey("");
      }}
    >
      <Field label="Name" check={name.trim() ? undefined : "Name the key."}>
        <Input value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Key">
        <Input required value={key} onChange={(e) => setKey(e.target.value)} />
      </Field>
      <button type="submit">Add</button>
    </Form>
  );
}

/** A form of two steps, the second shown once the first is sent. */
function TwoSteps({ onSubmit }: { onSubmit: () => void }) {
  const [step, setStep] = useState(1);
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  return (
    <Form
      onSubmit={(e) => {
        e.preventDefault();
        if (step === 1) {
          setStep(2);
          return;
        }
        onSubmit();
      }}
    >
      {step === 1 ? (
        <Field label="Name">
          <Input required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
      ) : (
        <Field label="Email">
          <Input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </Field>
      )}
      <button type="submit">{step === 1 ? "Continue" : "Send"}</button>
    </Form>
  );
}

/** A form whose screen checks a field itself as it's sent, and shows why it holds it back. */
function Rename({ onSubmit }: { onSubmit: () => void }) {
  const [shown, setShown] = useState(false);
  const [slug, setSlug] = useState("");
  const bad = !/^[a-z]+$/.test(slug);
  return (
    <Form
      onSubmit={(e) => {
        e.preventDefault();
        setShown(true);
        if (!bad) {
          onSubmit();
        }
      }}
    >
      <Field label="Title">
        <Input defaultValue="Shop" />
      </Field>
      <Field label="Slug" error={shown && bad ? "Use lowercase letters." : undefined}>
        <Input value={slug} onChange={(e) => setSlug(e.target.value)} />
      </Field>
      <button type="submit">Rename</button>
    </Form>
  );
}

/** A form whose screen says as people type that two fields differ, and won't send it while they do. */
function NewPassword({ onSubmit }: { onSubmit: () => void }) {
  const [password, setPassword] = useState("");
  const [again, setAgain] = useState("");
  const mismatch = again !== "" && again !== password;
  return (
    <Form
      onSubmit={(e) => {
        e.preventDefault();
        if (!mismatch) {
          onSubmit();
        }
      }}
    >
      <Field label="Password">
        <Input required value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <Field label="Again" error={mismatch ? "The two aren't the same." : undefined}>
        <Input required value={again} onChange={(e) => setAgain(e.target.value)} />
      </Field>
      <button type="submit">Save</button>
    </Form>
  );
}

/**
 * A form whose screen shows its last request's error under the field for
 * as long as the mutation keeps it, and empties itself once one goes
 * through.
 */
function Invite({ invite }: { invite: (email: string) => Promise<void> }) {
  const [email, setEmail] = useState("");
  const send = useMutation({ mutationFn: invite, onSuccess: () => setEmail("") });
  const reason = send.error?.message;
  return (
    <Form
      problems={reason ? { email: reason } : undefined}
      onSubmit={(e) => {
        e.preventDefault();
        send.mutate(email);
      }}
    >
      <Field label="Email" error={reason}>
        <Input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
      </Field>
      <button type="submit">Invite</button>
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

  it("starts over once it's sent, so a form the screen empties says nothing", async () => {
    const user = userEvent.setup();
    const added: string[] = [];
    renderWithProviders(<AddKey onSubmit={(key) => added.push(key)} />);
    // Held back first, so every field shows its problem.
    await user.click(screen.getByRole("button", { name: "Add" }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Name"), "laptop");
    await user.type(screen.getByLabelText("Key"), "ssh-ed25519 AAAA");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Add" }));
    expect(added).toEqual(["ssh-ed25519 AAAA"]);
    // The screen emptied both fields, which isn't a problem until someone
    // leaves them or sends the form again.
    expect(screen.getByLabelText("Key")).toHaveValue("");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByLabelText("Name")).not.toHaveAttribute("aria-invalid");
    expect(screen.getByLabelText("Key")).not.toHaveAttribute("aria-invalid");

    await user.click(screen.getByLabelText("Name"));
    await user.tab();
    expect(screen.getByText("Name the key.")).toBeInTheDocument();
    expect(screen.queryByText(/need attention/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Add" }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    expect(added).toHaveLength(1);
  });

  it("checks the fields of its next step as people leave them, not as they type", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    renderWithProviders(<TwoSteps onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Name"), "Ada");
    await user.click(screen.getByRole("button", { name: "Continue" }));

    const email = await screen.findByLabelText("Email");
    await user.type(email, "a");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(email).not.toHaveAttribute("aria-invalid");
    await user.tab();
    expect(
      screen.getByText("Enter an email address, such as name@example.com."),
    ).toBeInTheDocument();
    expect(screen.queryByText(/need attention/)).toBeNull();

    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(email).toHaveFocus();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("counts what the screen holds it back for as it's sent", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    renderWithProviders(<Rename onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Slug"), "Shop");
    await user.click(screen.getByRole("button", { name: "Rename" }));
    expect(onSubmit).not.toHaveBeenCalled();
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("Slug")).toHaveFocus();
    // Sent again as it is, it's held back again, for the same reason.
    await user.click(screen.getByRole("button", { name: "Rename" }));
    expect(onSubmit).not.toHaveBeenCalled();
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("Slug")).toHaveFocus();

    await user.clear(screen.getByLabelText("Slug"));
    await user.type(screen.getByLabelText("Slug"), "shop");
    expect(screen.queryByRole("alert")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Rename" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("counts a reason the screen showed before it was sent, which holds it back", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    renderWithProviders(<NewPassword onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Password"), "correct horse");
    await user.type(screen.getByLabelText("Again"), "correct hose");
    expect(screen.getByText("The two aren't the same.")).toBeInTheDocument();
    expect(screen.queryByText(/need attention/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(onSubmit).not.toHaveBeenCalled();
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("Again")).toHaveFocus();
  });

  it("takes focus to the first of the server's reasons when they arrive", () => {
    const { rerender } = renderWithProviders(<Signup onSubmit={() => {}} />);
    expect(screen.getByLabelText("Email")).not.toHaveFocus();
    rerender(<Signup onSubmit={() => {}} problems={{ email: "Someone uses this address." }} />);
    expect(screen.getByText("Someone uses this address.")).toBeInTheDocument();
    expect(screen.getByLabelText("Email")).toHaveFocus();
  });

  it("says how many fields the server's reasons are about once it was sent", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    const { rerender } = renderWithProviders(<Signup onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText("Name"), "ada");
    await user.type(screen.getByLabelText("Email"), "ada@example.com");
    await user.click(screen.getByRole("button", { name: "Send" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("alert")).toBeNull();

    rerender(<Signup onSubmit={onSubmit} problems={{ email: "Someone uses this address." }} />);
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("Email")).toHaveFocus();
    rerender(<Signup onSubmit={onSubmit} />);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("doesn't take the server's reasons from the time before for the screen holding it back", async () => {
    const user = userEvent.setup();
    const invited: string[] = [];
    renderWithProviders(
      <Invite
        invite={async (email) => {
          if (email === "ada@example.com") {
            throw new Error("Someone has this address already.");
          }
          invited.push(email);
        }}
      />,
    );
    const email = screen.getByLabelText("Email");
    await user.type(email, "ada@example.com");
    await user.click(screen.getByRole("button", { name: "Invite" }));
    expect(await screen.findByText("Someone has this address already.")).toBeInTheDocument();
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    await waitFor(() => expect(email).toHaveFocus());

    await user.clear(email);
    await user.type(email, "bob@example.com");
    const invite = screen.getByRole("button", { name: "Invite" });
    await user.click(invite);
    // The mutation keeps its error till a moment after it starts again,
    // which leaves focus where it was.
    await waitFor(() => expect(invited).toEqual(["bob@example.com"]));
    await waitFor(() => expect(email).toHaveValue(""));
    expect(invite).toHaveFocus();
    // Emptied once the invitation went through, the form says nothing.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(email).not.toHaveAttribute("aria-invalid");
    expect(invite).toHaveFocus();
  });
});
