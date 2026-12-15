import { describe, expect, it, vi, afterEach } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Badge, Button, DataTable, EmptyState, ErrorNote, Field, Input, Modal, Spinner, ToastProvider, useToast } from "@/components/ui";

afterEach(cleanup);

describe("Button", () => {
  it("runs its handler, and does nothing while disabled", async () => {
    const onClick = vi.fn();
    const { rerender } = render(<Button onClick={onClick}>Save</Button>);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(onClick).toHaveBeenCalledTimes(1);
    rerender(<Button onClick={onClick} disabled>Save</Button>);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(onClick).toHaveBeenCalledTimes(1);
  });
  it("cannot be pressed again while loading", async () => {
    const onClick = vi.fn();
    render(<Button loading onClick={onClick}>Create</Button>);
    const b = screen.getByRole("button", { name: /Create/ });
    expect((b as HTMLButtonElement).disabled).toBe(true);
    await userEvent.click(b);
    expect(onClick).not.toHaveBeenCalled();
  });
});

describe("Field", () => {
  it("ties its label to the control, so the control is found by its name", () => {
    render(<Field label="Email" hint="Where we write to">{(id) => <Input id={id} />}</Field>);
    expect(screen.getByLabelText("Email")).toBeTruthy();
    expect(screen.getByText("Where we write to")).toBeTruthy();
  });
  it("gives two fields different ids", () => {
    render(<><Field label="A">{(id) => <Input id={id} />}</Field><Field label="B">{(id) => <Input id={id} />}</Field></>);
    expect(screen.getByLabelText("A").id).not.toBe(screen.getByLabelText("B").id);
  });
});

describe("messages", () => {
  it("ErrorNote shows an Error's message as an alert, and something readable for anything else", () => {
    const { rerender } = render(<ErrorNote error={new Error("boom")} />);
    expect(screen.getByRole("alert").textContent).toContain("boom");
    rerender(<ErrorNote error={"plain"} />);
    expect(screen.getByRole("alert").textContent?.length).toBeGreaterThan(0);
  });
  it("Spinner announces what it is waiting for", () => {
    render(<Spinner label="Loading incidents" />);
    expect(screen.getByRole("status").textContent).toContain("Loading incidents");
  });
  it("EmptyState says what is missing", () => {
    render(<EmptyState title="No schedules">Create one.</EmptyState>);
    expect(screen.getByText("No schedules")).toBeTruthy();
    expect(screen.getByText("Create one.")).toBeTruthy();
  });
  it("Badge renders its text", () => {
    render(<Badge tone="green">Published</Badge>);
    expect(screen.getByText("Published")).toBeTruthy();
  });
});

describe("DataTable", () => {
  type Row = { id: string; name: string; n: number };
  const rows: Row[] = [{ id: "1", name: "bravo", n: 2 }, { id: "2", name: "alpha", n: 3 }, { id: "3", name: "charlie", n: 1 }];
  const columns = [
    { header: "Name", sort: (r: Row) => r.name, cell: (r: Row) => r.name },
    { header: "N", sort: (r: Row) => r.n, cell: (r: Row) => String(r.n) },
  ];
  const names = () => screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[0].textContent);

  it("sorts by a column, ascending then descending, and sorts numbers as numbers", async () => {
    render(<DataTable rows={rows} rowKey={(r: Row) => r.id} columns={columns} />);
    await userEvent.click(screen.getByRole("button", { name: /Name/ }));
    expect(names()).toEqual(["alpha", "bravo", "charlie"]);
    await userEvent.click(screen.getByRole("button", { name: /Name/ }));
    expect(names()).toEqual(["charlie", "bravo", "alpha"]);
    await userEvent.click(screen.getByRole("button", { name: /^N\b/ }));
    expect(names()).toEqual(["charlie", "bravo", "alpha"]); // 1, 2, 3
  });

  it("pages long lists, and the controls stop at the ends", async () => {
    const many: Row[] = Array.from({ length: 60 }, (_, i) => ({ id: String(i), name: `row-${String(i).padStart(2, "0")}`, n: i }));
    render(<DataTable rows={many} rowKey={(r: Row) => r.id} columns={columns} />);
    const first = screen.getByRole("button", { name: "First" }) as HTMLButtonElement;
    const next = screen.getByRole("button", { name: "Next" }) as HTMLButtonElement;
    expect(first.disabled).toBe(true);
    expect(screen.getByText(/Page 1 of/)).toBeTruthy();
    const onFirstPage = names().length;
    expect(onFirstPage).toBeLessThan(60);
    await userEvent.click(next);
    expect(screen.getByText(/Page 2 of/)).toBeTruthy();
    expect(first.disabled).toBe(false);
    await userEvent.click(screen.getByRole("button", { name: "Last" }));
    expect((screen.getByRole("button", { name: "Next" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("Modal", () => {
  // jsdom has no <dialog> methods; give it the two the component uses.
  function stubDialog() {
    HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
    HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); this.dispatchEvent(new Event("close")); };
  }
  it("names itself after its title and starts on its first field", () => {
    stubDialog();
    render(<Modal open onClose={() => {}} title="New service"><Field label="Name">{(id) => <Input id={id} />}</Field></Modal>);
    const d = screen.getByRole("dialog", { name: "New service" });
    expect(d).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
  });
  it("calls onClose from its close button", async () => {
    stubDialog();
    const onClose = vi.fn();
    render(<Modal open onClose={onClose} title="T"><p>body</p></Modal>);
    await userEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalled();
  });
  it("renders nothing inside while closed", () => {
    stubDialog();
    render(<Modal open={false} onClose={() => {}} title="Hidden"><p>secret body</p></Modal>);
    expect(screen.queryByText("secret body")).toBeNull();
  });
});

describe("toasts", () => {
  function Fire({ text, tone }: { text: string; tone?: "ok" | "err" }) {
    const toast = useToast();
    return <button onClick={() => toast(text, tone)}>fire</button>;
  }
  it("shows messages in a polite live region so a screen reader announces them", async () => {
    render(<ToastProvider><Fire text="Saved" /><Fire text="Nope" tone="err" /></ToastProvider>);
    const [a, b] = screen.getAllByRole("button", { name: "fire" });
    await userEvent.click(a);
    expect(screen.getByText("Saved")).toBeTruthy();
    await userEvent.click(b);
    expect(screen.getByText("Nope").closest("[aria-live=polite]")).toBeTruthy();
    expect(screen.getByText("Saved").closest("[aria-live=polite]")).toBeTruthy();
  });
});
