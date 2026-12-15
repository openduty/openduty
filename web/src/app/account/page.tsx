"use client";

import Link from "next/link";
import { useState, useSyncExternalStore } from "react";
import { api, session } from "@/lib/api";
import { Button, ErrorNote, Field, Input } from "@/components/ui";

export default function Account() {
  const hash = useSyncExternalStore((fn) => {
    window.addEventListener("hashchange", fn);
    return () => window.removeEventListener("hashchange", fn);
  }, () => window.location.hash, () => "");
  const params = new URLSearchParams(hash.slice(1));
  const invite = params.get("invite");
  const reset = params.get("reset");
  const [existing, setExisting] = useState(false);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState("");
  const [error, setError] = useState<unknown>(null);

  return (
    <main className="mx-auto max-w-md space-y-5 px-6 py-16">
      <h1 className="text-xl font-semibold">{invite ? "Join an organization" : reset ? "Choose a new password" : "Forgot your password?"}</h1>
      {done ? <p role="status">{done}</p> : (
        <form method="post" className="space-y-4" onSubmit={async (event) => {
          event.preventDefault();
          setBusy(true);
          setError(null);
          const data = Object.fromEntries(new FormData(event.currentTarget));
          try {
            if (invite) {
              const result = await api<{ org_id: string }>("POST", "/auth/invite", { ...data, token: invite, existing });
              session.org = result.org_id;
              if (existing) { window.location.replace("/app/incidents/"); return; }
              setDone("Account created. Sign in with the invited email address.");
            } else if (reset) {
              await api("POST", "/auth/reset-password", { ...data, token: reset });
              setDone("Password changed. Sign in again on each device.");
            } else {
              await api("POST", "/auth/forgot-password", data);
              setDone("If this address has a password account and email is configured, a reset link is on its way. Otherwise, contact your administrator.");
            }
          } catch (e) { setError(e); } finally { setBusy(false); }
        }}>
          {invite && <>
            <p className="text-sm">New here? Create an account for the address your administrator invited. If you already have one, sign in first and reopen this link.</p>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={existing} onChange={(e) => setExisting(e.target.checked)} />Use my signed-in account</label>
            {!existing && <Field label="Name">{id => <Input id={id} name="name" autoComplete="name" required maxLength={80} />}</Field>}
          </>}
          {!invite && !reset && <Field label="Email">{id => <Input id={id} name="email" type="email" autoComplete="email" required />}</Field>}
          {(reset || (invite && !existing)) && <Field label="New password">{id => <Input id={id} name="password" type="password" autoComplete="new-password" minLength={8} maxLength={200} required />}</Field>}
          {error !== null && <ErrorNote error={error} />}
          <Button type="submit" disabled={busy}>{invite ? "Accept invitation" : reset ? "Reset password" : "Send reset link"}</Button>
        </form>
      )}
      <Link className="block text-sm text-blue-600 dark:text-blue-400" href="/login/">Sign in</Link>
    </main>
  );
}
