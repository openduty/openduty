"use client";

import { Field, Input, Select } from "@/components/ui";
import type { CustomKind, CustomProp } from "@/lib/api";

/** What the user typed for each option of a custom kind. Booleans are "true"/"" so every value is a string. */
export type CustomValues = Record<string, string>;

export function initialCustom(cfg: Record<string, unknown>): CustomValues {
  const out: CustomValues = {};
  for (const [k, v] of Object.entries(cfg)) {
    if (typeof v === "string" || typeof v === "number") out[k] = String(v);
    else if (typeof v === "boolean") out[k] = v ? "true" : "false";
  }
  return out;
}

/** Turns the form's text into the typed config the declaration describes. Blank means "not set". */
export function customConfig(kind: CustomKind, values: CustomValues): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [name, p] of Object.entries(kind.config.properties ?? {})) {
    const raw = (values[name] ?? "").trim();
    const label = p.title || name;
    if (p.type === "boolean") {
      if (raw === "true") out[name] = true;
      else if (raw === "false") out[name] = false;
      continue;
    }
    if (raw === "") continue;
    if (p.type === "string") out[name] = values[name];
    else {
      const n = Number(raw);
      if (!Number.isFinite(n) || (p.type === "integer" && !Number.isInteger(n))) throw new Error(`${label} must be ${p.type === "integer" ? "a whole number" : "a number"}`);
      if (p.minimum !== undefined && n < p.minimum) throw new Error(`${label} must be at least ${p.minimum}`);
      if (p.maximum !== undefined && n > p.maximum) throw new Error(`${label} must be at most ${p.maximum}`);
      out[name] = n;
    }
  }
  return out;
}

/** Only secrets the user filled in are sent; the kind's declaration limits which names exist. */
export function customSecrets(kind: CustomKind, values: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const name of kind.secrets) if ((values[name] ?? "") !== "") out[name] = values[name];
  return out;
}

interface Props {
  kind: CustomKind;
  values: CustomValues;
  onChange: (v: CustomValues) => void;
  secretValues: Record<string, string>;
  onSecretChange: (v: Record<string, string>) => void;
  /** Agent labels text; undefined hides the field (editing keeps the check's agents). */
  labels?: string;
  onLabels: (v: string) => void;
  hasSecrets: boolean;
}

/** The option form drawn from a custom kind's declaration. Core validates the same rules again on save. */
export function CustomFields({ kind, values, onChange, secretValues, onSecretChange, labels, onLabels, hasSecrets }: Props) {
  const required = new Set(kind.config.required ?? []);
  const set = (name: string, v: string) => onChange({ ...values, [name]: v });
  const props = Object.entries(kind.config.properties ?? {});
  const hint = (p: CustomProp) => {
    const bits: string[] = [];
    if (p.description) bits.push(p.description);
    if (p.minimum !== undefined || p.maximum !== undefined) bits.push(`${p.minimum ?? "…"} to ${p.maximum ?? "…"}`);
    if (p.default !== undefined) bits.push(`default ${String(p.default)}`);
    return bits.join(". ") || undefined;
  };
  return (
    <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
      <legend className="px-1 text-xs font-medium text-slate-500">{kind.title} options</legend>
      <p className="text-xs text-slate-500">Run by your own agents that offer this check type ({kind.agents} {kind.agents === 1 ? "agent does" : "agents do"} now). OpenDuty only stores these options and passes them on; it does not run anything itself.</p>
      {labels !== undefined && (
        <Field label="Only on agents with labels" hint="Optional, like site=lab. Blank means any agent that offers this type.">{(id) => <Input id={id} className="font-mono" placeholder="site=lab" value={labels} onChange={(e) => onLabels(e.target.value)} />}</Field>
      )}
      <div className="grid grid-cols-2 gap-3">
        {props.map(([name, p]) => {
          const label = p.title || name;
          if (p.enum) {
            return (
              <Field key={name} label={label} hint={hint(p)}>
                {(id) => (
                  <Select id={id} required={required.has(name)} value={values[name] ?? ""} onChange={(e) => set(name, e.target.value)}>
                    <option value="">{required.has(name) ? "Choose…" : "Not set"}</option>
                    {p.enum!.map((v) => <option key={String(v)} value={String(v)}>{String(v)}</option>)}
                  </Select>
                )}
              </Field>
            );
          }
          if (p.type === "boolean") {
            return (
              <label key={name} className="flex items-center gap-2 self-end pb-2 text-sm">
                <input type="checkbox" checked={values[name] === "true"} onChange={(e) => set(name, e.target.checked ? "true" : "false")} /> {label}
              </label>
            );
          }
          const numeric = p.type === "integer" || p.type === "number";
          return (
            <Field key={name} label={label} hint={hint(p)}>
              {(id) => (
                <Input id={id} required={required.has(name)} inputMode={numeric ? (p.type === "integer" ? "numeric" : "decimal") : undefined}
                  minLength={p.minLength} maxLength={p.maxLength} placeholder={p.default !== undefined ? String(p.default) : undefined}
                  value={values[name] ?? ""} onChange={(e) => set(name, e.target.value)} />
              )}
            </Field>
          );
        })}
      </div>
      {kind.secrets.length > 0 && (
        <div className="space-y-2">
          <p className="text-sm font-medium">Secrets</p>
          <div className="grid grid-cols-2 gap-3">
            {kind.secrets.map((name) => (
              <Field key={name} label={name} hint={hasSecrets ? "Leave blank to keep what is stored." : undefined}>
                {(id) => <Input id={id} type="password" autoComplete="new-password" value={secretValues[name] ?? ""} onChange={(e) => onSecretChange({ ...secretValues, [name]: e.target.value })} />}
              </Field>
            ))}
          </div>
          <p className="text-xs text-slate-500">Stored encrypted and never shown again. They are sent only to agents that offer this check type and match the labels above.</p>
        </div>
      )}
    </fieldset>
  );
}
