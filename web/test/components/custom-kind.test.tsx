import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { CustomFields, customConfig, customSecrets, initialCustom, type CustomValues } from "@/components/custom-kind-fields";
import type { CustomKind } from "@/lib/api";

afterEach(cleanup);

const kind: CustomKind = {
  name: "probe", title: "Probe", target_label: "Host", target_placeholder: "db1", agents: 2, secrets: ["token"],
  config: {
    required: ["count"],
    properties: {
      count: { type: "integer", title: "Count", minimum: 1, maximum: 10 },
      mode: { type: "string", title: "Mode", enum: ["fast", "slow"] },
      note: { type: "string", title: "Note", maxLength: 5 },
      ratio: { type: "number", title: "Ratio" },
      tls: { type: "boolean", title: "Use TLS" },
    },
  },
};

describe("custom kind form helpers", () => {
  it("turns typed text into the typed config, skipping blanks", () => {
    expect(customConfig(kind, { count: "3", mode: "fast", ratio: "0.5", tls: "true" })).toEqual({ count: 3, mode: "fast", ratio: 0.5, tls: true });
    expect(customConfig(kind, { count: "3", note: "  ", tls: "false" })).toEqual({ count: 3, tls: false });
    expect(customConfig(kind, {})).toEqual({});
  });
  it("refuses values the declaration rules out, naming the option", () => {
    expect(() => customConfig(kind, { count: "0" })).toThrow(/Count must be at least 1/);
    expect(() => customConfig(kind, { count: "11" })).toThrow(/at most 10/);
    expect(() => customConfig(kind, { count: "1.5" })).toThrow(/whole number/);
    expect(() => customConfig(kind, { count: "x" })).toThrow(/whole number/);
    expect(() => customConfig(kind, { ratio: "abc" })).toThrow(/Ratio must be a number/);
  });
  it("sends only secrets that were filled in and declared", () => {
    expect(customSecrets(kind, { token: "s", other: "x" })).toEqual({ token: "s" });
    expect(customSecrets(kind, { token: "" })).toEqual({});
  });
  it("reads stored options back into text", () => {
    expect(initialCustom({ count: 4, mode: "slow", tls: false, nested: { a: 1 } })).toEqual({ count: "4", mode: "slow", tls: "false" });
  });
});

function Harness({ labels }: { labels?: string }) {
  const [v, setV] = useState<CustomValues>({});
  const [s, setS] = useState<Record<string, string>>({});
  const [l, setL] = useState(labels);
  return (
    <>
      <CustomFields kind={kind} values={v} onChange={setV} secretValues={s} onSecretChange={setS} labels={l} onLabels={setL} hasSecrets={false} />
      <output data-testid="cfg">{JSON.stringify(customConfig(kind, v))}</output>
    </>
  );
}

describe("CustomFields", () => {
  it("draws one control per declared option, with the right kind of input", async () => {
    render(<Harness labels="" />);
    expect(screen.getByLabelText("Count")).toHaveProperty("inputMode", "numeric");
    expect(screen.getByLabelText("Mode").tagName).toBe("SELECT");
    expect(screen.getByLabelText("Use TLS")).toHaveProperty("type", "checkbox");
    expect(screen.getByLabelText("Note")).toHaveProperty("maxLength", 5);
    expect((screen.getByLabelText("Count") as HTMLInputElement).required).toBe(true);
    expect(screen.getByLabelText("token")).toHaveProperty("type", "password");
    expect(screen.getByLabelText("Only on agents with labels")).toBeTruthy();
    expect(screen.getByText(/2 agents do now/)).toBeTruthy();
  });
  it("hides the labels field when editing", () => {
    render(<Harness />);
    expect(screen.queryByLabelText("Only on agents with labels")).toBeNull();
  });
  it("edits flow into the typed config", async () => {
    const u = userEvent.setup();
    render(<Harness labels="" />);
    await u.type(screen.getByLabelText("Count"), "7");
    await u.selectOptions(screen.getByLabelText("Mode"), "slow");
    await u.click(screen.getByLabelText("Use TLS"));
    expect(JSON.parse(screen.getByTestId("cfg").textContent!)).toEqual({ count: 7, mode: "slow", tls: true });
  });
});
