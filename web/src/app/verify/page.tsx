"use client";

import Link from "next/link";
import { useState, useSyncExternalStore } from "react";
import { Button, ErrorNote } from "@/components/ui";
import { confirmEmail } from "@/lib/auth";

/**
 * Where the link in the confirmation email lands. Opening it only shows a button: the address is confirmed when the
 * person presses it, so a mail scanner that opens every link cannot confirm anyone's account.
 */
export default function Verify() {
  // The token is not known to the static render, so it is read as an external store.
  const search = useSyncExternalStore(() => () => {}, () => window.location.search, () => "");
  const token = new URLSearchParams(search).get("token") ?? "";
  const [state, setState] = useState<"idle" | "done">("idle");
  const [already, setAlready] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);

  async function confirm() {
    setBusy(true);
    setErr(null);
    try {
      const r = await confirmEmail(token);
      setAlready(r.already_verified);
      setState("done");
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm space-y-4 rounded-md border border-slate-200 bg-white p-8 dark:border-slate-800 dark:bg-slate-950">
        <div>
          <p aria-hidden className="font-mono text-3xl font-black tracking-tight text-brand-600 dark:text-brand-500">OPENDUTY</p>
          <h1 className="mt-2 text-sm text-slate-500 dark:text-slate-400">Confirm your email address</h1>
        </div>
        {state === "done" ? (
          <div className="space-y-3 text-sm" role="status">
            <p className="font-medium">{already ? "Your address was already confirmed." : "Your address is confirmed."}</p>
            <p className="text-slate-600 dark:text-slate-400">You can sign in now.</p>
            <Link href="/login/" className="inline-block font-medium text-brand-700 underline dark:text-brand-400">Go to sign in</Link>
          </div>
        ) : !token ? (
          <div className="space-y-3 text-sm" role="alert">
            <p>This link is incomplete.</p>
            <p className="text-slate-600 dark:text-slate-400">Open the link from the email exactly as it was sent, or <Link href="/login/" className="font-medium text-brand-700 underline dark:text-brand-400">sign in</Link> to ask for a new one.</p>
          </div>
        ) : (
          <div className="space-y-4">
            {err !== null && <ErrorNote error={err} />}
            <p className="text-sm text-slate-600 dark:text-slate-400">Press the button to finish setting up your account.</p>
            <Button type="button" loading={busy} className="w-full" onClick={() => void confirm()}>Confirm my email address</Button>
          </div>
        )}
      </div>
    </div>
  );
}
