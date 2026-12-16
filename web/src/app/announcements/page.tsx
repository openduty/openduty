"use client";

import { Suspense } from "react";
import { useSearchParams } from "next/navigation";
import { Announcements } from "@/components/announcements";

function PublicFeed() {
  const org = useSearchParams().get("org") ?? "";
  if (!/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(org)) return <p>Invalid organization ID.</p>;
  return <Announcements key={org} org={org} />;
}

export default function Page() {
  return <main className="mx-auto max-w-3xl p-4">
    <h1 className="mb-4 text-xl font-semibold">Public status announcements</h1>
    <Suspense><PublicFeed /></Suspense>
  </main>;
}
