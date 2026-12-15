"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import useSWR from "swr";
import { Button, ErrorNote, Field, Input, Spinner } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { AuthConfig } from "@/lib/api";
import { register, resendVerification } from "@/lib/auth";

export default function Register() {
  const router = useRouter();
  const { data: cfg, error: cfgError } = useSWR<AuthConfig>("/auth/config", fetcher, { shouldRetryOnError: false });
  const [v, setV] = useState({ name: "", email: "", password: "", organization: "" });
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  // Set once the account exists but its address still has to be confirmed: nobody is signed in yet.
  const [confirmEmail, setConfirmEmail] = useState<string | null>(null);
  const [resent, setResent] = useState(false);
  const set = (k: keyof typeof v) => (e: React.ChangeEvent<HTMLInputElement>) => setV({ ...v, [k]: e.target.value });

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setErr(null);
    try {
      const pending = await register(v);
      if (pending) setConfirmEmail(pending.confirmEmail);
      else router.replace("/incidents/");
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }

  async function resend() {
    if (!confirmEmail) return;
    setBusy(true);
    setErr(null);
    try {
      await resendVerification(confirmEmail);
      setResent(true);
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
          <h1 className="mt-2 text-sm text-slate-500 dark:text-slate-400">Create your account</h1>
        </div>
        {confirmEmail ? (
          <div className="space-y-3 text-sm" role="status">
            <p className="font-medium">Check your email</p>
            <p className="text-slate-600 dark:text-slate-400">
              We sent a link to <span className="font-medium text-slate-900 dark:text-slate-100">{confirmEmail}</span>. Open it to confirm your address, then sign in. Until then the account cannot be used.
            </p>
            {err !== null && <ErrorNote error={err} />}
            {resent && <p className="text-slate-600 dark:text-slate-400">If that address is waiting to be confirmed, we sent the link again.</p>}
            <div className="flex items-center gap-3">
              <Button type="button" size="sm" variant="ghost" loading={busy} onClick={() => void resend()}>Send the link again</Button>
              <Link href="/login/" className="font-medium text-brand-700 underline dark:text-brand-400">Go to sign in</Link>
            </div>
          </div>
        ) : !cfg && !cfgError ? (
          <Spinner />
        ) : !cfg?.registration ? (
          <div className="space-y-3 text-sm" role="status">
            <p>Creating accounts is turned off on this server.</p>
            <p className="text-slate-600 dark:text-slate-400">Ask an administrator for an invitation, or <Link href="/login/" className="font-medium text-brand-700 underline dark:text-brand-400">sign in</Link>.</p>
          </div>
        ) : (
          <form onSubmit={submit} className="space-y-4">
            {err !== null && <ErrorNote error={err} />}
            <Field label="Your name">{(id) => <Input id={id} autoComplete="name" required autoFocus maxLength={80} value={v.name} onChange={set("name")} />}</Field>
            <Field label="Email">{(id) => <Input id={id} type="email" autoComplete="username" required value={v.email} onChange={set("email")} />}</Field>
            <Field label="Password" hint="At least 8 characters.">{(id) => <Input id={id} type="password" autoComplete="new-password" required minLength={8} maxLength={200} value={v.password} onChange={set("password")} />}</Field>
            <Field label="Organization" hint="Your team or company. You can leave this blank.">{(id) => <Input id={id} autoComplete="organization" maxLength={80} value={v.organization} onChange={set("organization")} />}</Field>
            <Button type="submit" loading={busy} className="w-full">Create account</Button>
            <p className="text-center text-sm text-slate-600 dark:text-slate-400">
              Already have an account? <Link href="/login/" className="font-medium text-brand-700 underline dark:text-brand-400">Sign in</Link>
            </p>
          </form>
        )}
      </div>
    </div>
  );
}
