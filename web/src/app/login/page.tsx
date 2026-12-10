"use client";

import { useRouter } from "next/navigation";
import { Suspense, useState } from "react";
import { Button, ErrorNote, Field, Input } from "@/components/ui";
import { signIn } from "@/lib/auth";

function LoginForm() {
  const router = useRouter();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setErr(null);
    try {
      await signIn(email, password);
      // Only same-site paths are honoured, so a crafted link cannot redirect off-site.
      const next = new URLSearchParams(window.location.search).get("next") ?? "";
      router.replace(next.startsWith("/") && !next.startsWith("//") ? next : "/incidents/");
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <form onSubmit={submit} className="w-full max-w-sm space-y-4 rounded-md border border-slate-200 bg-white p-8 dark:border-slate-800 dark:bg-slate-950">
        <div>
          <p aria-hidden className="font-mono text-3xl font-black tracking-tight text-brand-600 dark:text-brand-500">OPENDUTY</p>
          <h1 className="mt-2 text-sm text-slate-500 dark:text-slate-400">Sign in to continue</h1>
        </div>
        {err !== null && <ErrorNote error={err} />}
        <Field label="Email">{(id) => <Input id={id} type="email" autoComplete="username" required autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />}</Field>
        <Field label="Password">{(id) => <Input id={id} type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />}</Field>
        <Button type="submit" loading={busy} className="w-full">Sign in</Button>
      </form>
    </div>
  );
}

export default function Login() {
  return (
    <Suspense>
      <LoginForm />
    </Suspense>
  );
}
