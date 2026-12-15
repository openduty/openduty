import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader } from "@/components/ui";
import { fetcher, type ContactMethod, type NotificationRule } from "@/lib/api";
import { useAuth } from "@/lib/auth";

export function GettingStarted({ hasService }: { hasService?: boolean }) {
  const { me } = useAuth();
  const key = `getting-started:${me.org_id}:${me.user.id}`;
  const [dismissed, setDismissed] = useState(() => {
    try { return localStorage.getItem(key) === "1"; } catch { return false; }
  });
  const { data: contacts } = useSWR<{ contact_methods: ContactMethod[] }>(dismissed ? null : "/me/contact-methods", fetcher);
  const { data: rules } = useSWR<{ notification_rules: NotificationRule[] }>(dismissed ? null : "/me/notification-rules", fetcher);
  const { data: policies } = useSWR<{ escalation_policies: unknown[] }>(dismissed ? null : "/escalation-policies", fetcher);
  if (dismissed || !contacts || !rules || !policies || hasService === undefined) return null;

  const steps = [
    { label: "Add a contact method", href: "/settings/#contacts", done: contacts.contact_methods.length > 0 },
    { label: "Add a notification rule", href: "/settings/#rules", done: rules.notification_rules.length > 0 },
    { label: "Create an escalation policy", href: "/services/#policies", done: policies.escalation_policies.length > 0 },
    { label: "Create a service", href: "/services/", done: hasService },
  ];
  if (steps.every(step => step.done)) return null;

  return <Card className="mb-4">
    <CardHeader title="Getting started" action={<Button size="sm" variant="secondary" onClick={() => {
      setDismissed(true);
      try { localStorage.setItem(key, "1"); } catch { /* Storage may be disabled. */ }
    }}>Dismiss</Button>} />
    <div className="space-y-3 p-4 text-sm">
      <ol className="grid gap-2 sm:grid-cols-2">
        {steps.map(step => <li key={step.href}>
          <span aria-hidden>{step.done ? "✓" : "○"} </span>
          <span className="sr-only">{step.done ? "Complete" : "Next step"} </span>
          <Link className="underline" href={step.href}>{step.label}</Link>
        </li>)}
      </ol>
      {!me.can.manage && <p>Ask a team administrator to create policies and services.</p>}
      <div className="flex flex-wrap gap-4">
        <Link className="underline" href="/settings/#test-contact">Send a test notification</Link>
        {me.can.respond && <Link className="underline" href="/incidents/?new=1">Trigger a test incident</Link>}
      </div>
    </div>
  </Card>;
}
