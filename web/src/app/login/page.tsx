"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { Suspense, useEffect, useState, useSyncExternalStore } from "react";
import useSWR from "swr";
import { Button, ErrorNote, Field, Input } from "@/components/ui";
import { ApiError, fetcher } from "@/lib/api";
import type { AuthConfig } from "@/lib/api";
import { exchangeSso, resendVerification, signIn, signInSecondStep } from "@/lib/auth";
import { safeNext } from "@/lib/signin";

// Only fixed texts are shown for sign-in errors, never anything from the address.
const ssoErrors: Record<string, string> = {
  denied: "There is no account for that sign-in. Ask an administrator to add you.",
  no_access: "Your account does not belong to any organization yet.",
  domain: "Accounts from that email domain are not allowed here.",
  expired: "That sign-in took too long or was started in another browser. Please try again.",
  provider: "The identity provider declined the sign-in.",
  failed: "The identity provider's answer could not be verified.",
  not_configured: "Single sign-on is not set up.",
};

// Only same-site paths are honoured, so a crafted link cannot redirect off-site.
function nextPath(): string {
  return safeNext(new URLSearchParams(window.location.search).get("next"), "/incidents/");
}

function LoginForm() {
  const router = useRouter();
  const { data: cfg } = useSWR<AuthConfig>("/auth/config", fetcher, { shouldRetryOnError: false });
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [challenge, setChallenge] = useState<string | null>(null);
  const [code, setCode] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [exchangeFailed, setExchangeFailed] = useState(false);
  // The password was right but the address is not confirmed yet: offer the link again. Kept apart from the error so
  // sending it does not clear the very thing that offered it.
  const [needsConfirm, setNeedsConfirm] = useState(false);
  const [resent, setResent] = useState(false);
  // Mount the password form after hydration so autofill and early typing reach React.
  const search = useSyncExternalStore(() => () => {}, () => window.location.search, () => null);
  const q = new URLSearchParams(search ?? "");
  const returning = q.get("sso") === "1" && !exchangeFailed;
  const [dismissed, setDismissed] = useState(false);
  const urlNotice = exchangeFailed ? ssoErrors.expired : ssoErrors[q.get("sso_error") ?? ""] ?? null;
  const notice = dismissed ? null : urlNotice;

  useEffect(() => {
    if (new URLSearchParams(window.location.search).get("sso") !== "1") return;
    exchangeSso().then(
      () => router.replace(nextPath()),
      () => setExchangeFailed(true),
    );
  }, [router]);

  async function run(fn: () => Promise<unknown>) {
    setBusy(true);
    setErr(null);
    setDismissed(true);
    setNeedsConfirm(false);
    setResent(false);
    try {
      await fn();
    } catch (e) {
      if (e instanceof ApiError && e.code === "email_unverified") setNeedsConfirm(true);
      // An expired challenge or a locked account sends the person back to the right place.
      if (e instanceof ApiError && e.status === 401 && challenge && /expired|start again/i.test(e.message)) {
        setChallenge(null);
        setCode("");
      }
      setErr(e);
    } finally {
      setBusy(false);
    }
  }

  async function resend() {
    setBusy(true);
    try {
      await resendVerification(email);
      setResent(true);
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  }

  const first = (e: React.FormEvent) => {
    e.preventDefault();
    void run(async () => {
      const step = await signIn(email, password);
      if (step) {
        setChallenge(step.challenge);
        setPassword("");
      } else router.replace(nextPath());
    });
  };
  const second = (e: React.FormEvent) => {
    e.preventDefault();
    void run(async () => {
      await signInSecondStep(challenge ?? "", code.trim());
      router.replace(nextPath());
    });
  };

  const sso = cfg?.sso.enabled ? cfg.sso : null;
  const passwords = search !== null && (cfg?.password ?? true);
  const startUrl = sso ? `${sso.start_url}?next=${encodeURIComponent(nextPath())}` : "";

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm space-y-4 rounded-md border border-slate-200 bg-white p-8 dark:border-slate-800 dark:bg-slate-950">
        <div>
          <p aria-hidden className="font-mono text-3xl font-black tracking-tight text-brand-600 dark:text-brand-500">OPENDUTY</p>
          <h1 className="mt-2 text-sm text-slate-500 dark:text-slate-400">{challenge ? "Two-factor authentication" : "Sign in to continue"}</h1>
          <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">Self-hosted on-call and incident paging.</p>
        </div>
        {notice && <p role="alert" className="rounded border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-200">{notice}</p>}
        {err !== null && <ErrorNote error={err} />}
        {needsConfirm && !challenge && (
          <div className="space-y-2 text-sm">
            {resent ? (
              <p className="text-slate-600 dark:text-slate-400">If that address is waiting to be confirmed, we sent the link again. It can take a minute to arrive.</p>
            ) : (
              <Button type="button" size="sm" variant="ghost" loading={busy} onClick={() => void resend()}>Send the confirmation link again</Button>
            )}
          </div>
        )}
        {returning ? (
          <p className="text-sm text-slate-500">Signing you in…</p>
        ) : challenge ? (
          <form onSubmit={second} className="space-y-4">
            <Field label="Code" hint="The 6-digit code from your authenticator app, or one of your recovery codes.">
              {(id) => <Input id={id} inputMode="text" autoComplete="one-time-code" required autoFocus value={code} onChange={(e) => setCode(e.target.value)} />}
            </Field>
            <Button type="submit" loading={busy} className="w-full">Verify</Button>
            <Button type="button" variant="ghost" className="w-full" onClick={() => { setChallenge(null); setCode(""); setErr(null); }}>Start again</Button>
          </form>
        ) : (
          <>
            {passwords && (
              <form onSubmit={first} className="space-y-4">
                <Field label="Email">{(id) => <Input id={id} type="email" autoComplete="username" required autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />}</Field>
                <Field label="Password">{(id) => <Input id={id} type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />}</Field>
                <Button type="submit" loading={busy} className="w-full">Sign in</Button>
              </form>
            )}
            {passwords && !challenge && <Link className="block text-sm text-blue-600 dark:text-blue-400" href="/account/">Forgot your password?</Link>}
            {cfg?.registration && passwords && !challenge && (
              <p className="text-center text-sm text-slate-600 dark:text-slate-400">
                New here? <Link href="/register/" className="font-medium text-brand-700 underline dark:text-brand-400">Create an account</Link>
              </p>
            )}
            {sso && (
              <a href={startUrl} className="flex w-full items-center justify-center rounded border border-slate-300 px-3 py-2 text-sm font-medium hover:bg-slate-100 dark:border-slate-800 dark:hover:bg-slate-900">
                {sso.label}
              </a>
            )}
          </>
        )}
      </div>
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
