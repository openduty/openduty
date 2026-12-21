import argparse
import json
import os
import re
from http.client import HTTPSConnection, HTTPException
from uuid import UUID

SERVICES = {
    "google": ("Google", "www.google.com"),
    "gmail": ("Gmail", "gmail.google.com"),
    "github": ("GitHub", "github.com"),
    "cloudflare": ("Cloudflare", "www.cloudflare.com"),
    "aws": ("AWS", "aws.amazon.com"),
    "chatgpt": ("ChatGPT", "chatgpt.com"),
    "openai-api": ("OpenAI API", "status.openai.com"),
    "slack": ("Slack", "slack.com"),
    "discord": ("Discord", "discord.com"),
    "zoom": ("Zoom", "www.zoom.com"),
    "microsoft-365": ("Microsoft 365", "www.microsoft365.com"),
    "x": ("X", "x.com"),
    "stripe": ("Stripe", "stripe.com"),
    "anthropic-api": ("Anthropic API", "status.anthropic.com"),
    "xai": ("xAI", "x.ai"),
    "vercel": ("Vercel", "vercel.com"),
    "twilio": ("Twilio", "www.twilio.com"),
    "supabase": ("Supabase", "supabase.com"),
    "linear": ("Linear", "linear.app"),
    "npm": ("npm", "www.npmjs.com"),
}
PAGE = dict(slug="openduty-public-reporter", title="Public endpoint availability", audience="public")
SELECTOR = {"public_reporter": "true"}


def unique_keys(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate approval field or service")
    return result


def plan(approvals):
    if not isinstance(approvals, dict) or approvals.keys() - SERVICES.keys():
        raise ValueError("expected approvals keyed by known service slugs")
    selected = {}
    for slug, (name, host) in SERVICES.items():
        url = f"https://{host}/"
        approval = approvals.get(slug, {})
        if (isinstance(approval, dict) and approval.get("url") == url
                and approval.get("robots_allowed") is True and approval.get("tos_allowed") is True):
            selected[slug] = dict(name="public-" + slug, kind="http", target=url,
                                  interval_seconds=150, timeout_seconds=10, confirm_quorum=2,
                                  agent_selector=SELECTOR, config={"follow_redirects": False})
        print("approved" if slug in selected else "skip", slug, name, url)
    return selected


def require_fields(row, expected):
    for key, value in expected.items():
        if row.get(key) != value:
            raise ValueError(f"{row['id']}: conflicting {key}, inspect before retrying")


def provision(api, org, policy, regions, selected):
    me = api("me")
    if me["org_id"] != org or not me["can"]["manage"]:
        raise ValueError("expected manager in the dedicated reporter org")
    if not any(p["id"] == policy and p["steps"] for p in api("escalation-policies")["escalation_policies"]):
        raise ValueError("missing escalation policy or steps")
    agents = [a for a in api("agents")["agents"]
              if a["state"] == "active" and a["labels"].get("public_reporter") == "true"]
    if (len(regions) != 3 or len(agents) != 3 or len({a["id"] for a in agents}) != 3
            or any(a["stale"] or "hosted" in a["labels"] for a in agents)
            or {a["labels"].get("region") for a in agents} != regions):
        raise ValueError("need exactly one fresh private reporter agent in each of three verified regions")

    services = {s["slug"]: s for s in api("services?archived=include")["services"]}
    checks = api("checks")["checks"]
    pages = api("status-pages")["status_pages"]
    if services.keys() - selected.keys() or len(pages) > 1:
        raise ValueError("unexpected services or pages, check org and review revoked approvals")
    page = pages[0] if pages else None
    components = {}
    if page:
        require_fields(page, PAGE)
        if page["posts"] or page["domains"]:
            raise ValueError("unexpected posts or domains on reporter page")
        components = {c["service_id"]: c for c in page["components"] or []}

    existing = set()
    for check in checks:
        slug = check["name"].removeprefix("public-")
        if slug not in services or check.get("secrets"):
            raise ValueError("unexpected check or credentials")
        require_fields(check, dict(selected[slug], service_id=services[slug]["id"],
                                   enabled=True, assigned_agents=3))
        existing.add(slug)

    for slug, service in services.items():
        name = SERVICES[slug][0]
        require_fields(service, dict(name=name, escalation_policy_id=policy, archived=False, auto_resolve=True))
        if service["id"] in components:
            require_fields(components[service["id"]], dict(display_name=name))

    if not page:
        page = api("status-pages", dict(PAGE, published=False))
        page["published"] = False
    path = f"status-pages/{page['id']}"
    for position, (slug, (name, _)) in enumerate(SERVICES.items()):
        if slug not in selected:
            continue
        service = services.get(slug) or api("services", dict(
            name=name, slug=slug, escalation_policy_id=policy, auto_resolve=True))
        sid = service["id"]
        if slug not in existing:
            result = api("checks", dict(selected[slug], service_id=sid, recovery_quorum=2))
            if result["matching_agents"] != 3:
                raise ValueError("agent inventory changed, immediately disable check " + result["id"])
        if sid not in components:
            api(path + "/components", dict(service_id=sid, display_name=name, position=position))
        print(slug, sid, "created check" if slug not in existing else "existing check")
    if not page["published"]:
        api(path + "/publish", {"published": True})


def main():
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--approvals", type=argparse.FileType("r"))
    parser.add_argument("--verified-regions", nargs=3)
    parser.add_argument("--apply", action="store_true", help="start checks and publish publicly")
    args = parser.parse_args()
    selected = plan(json.load(args.approvals, object_pairs_hook=unique_keys) if args.approvals else {})
    if not args.apply or not selected:
        return
    regions = args.verified_regions or []
    if not all(re.fullmatch("[a-z0-9][a-z0-9-]*", r) for r in regions) or len(set(regions)) != 3:
        parser.error("supply three distinct --verified-regions")
    org = str(UUID(os.environ["OPENDUTY_PUBLIC_REPORTER_ORG_ID"]))
    policy = str(UUID(os.environ["OPENDUTY_REPORTER_POLICY_ID"]))
    host = os.environ["OPENDUTY_REPORTER_HOST"]
    if not re.fullmatch(r"[a-zA-Z0-9.-]+(:[0-9]+)?", host):
        parser.error("expected a core hostname with optional port")
    headers = {"Authorization": "Bearer " + os.environ["OPENDUTY_SESSION"],
               "X-OpenDuty-Org": org, "Content-Type": "application/json"}

    def api(path, body=None):
        conn = HTTPSConnection(host, timeout=20)
        try:
            conn.request("GET" if body is None else "POST", "/api/v1/" + path,
                         None if body is None else json.dumps(body), headers)
            response = conn.getresponse()
            if not 200 <= response.status < 300:
                raise ValueError(f"{path}: HTTP {response.status}")
            return json.load(response)
        finally:
            conn.close()

    provision(api, org, policy, set(regions), selected)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, HTTPException) as error:
        raise SystemExit(str(error))
