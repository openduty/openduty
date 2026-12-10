import { AlertTriangle, CheckCircle2, Eye, MinusCircle, Wrench } from "lucide-react";
import { Badge } from "@/components/ui";
import type { Incident } from "@/lib/api";

export function StateBadge({ state }: { state: Incident["state"] }) {
  switch (state) {
    case "triggered":
      return (
        <Badge tone="red">
          <AlertTriangle className="h-3 w-3" aria-hidden />
          Triggered
        </Badge>
      );
    case "acknowledged":
      return (
        <Badge tone="amber">
          <Eye className="h-3 w-3" aria-hidden />
          Acknowledged
        </Badge>
      );
    case "resolved":
      return (
        <Badge tone="green">
          <CheckCircle2 className="h-3 w-3" aria-hidden />
          Resolved
        </Badge>
      );
    case "maintenance":
      return (
        <Badge tone="blue">
          <Wrench className="h-3 w-3" aria-hidden />
          Held (maintenance)
        </Badge>
      );
    default:
      return (
        <Badge>
          <MinusCircle className="h-3 w-3" aria-hidden />
          {state}
        </Badge>
      );
  }
}

export const UrgencyBadge = ({ urgency }: { urgency: "high" | "low" }) => (
  <Badge tone={urgency === "high" ? "violet" : "slate"}>{urgency === "high" ? "High" : "Low"}</Badge>
);
