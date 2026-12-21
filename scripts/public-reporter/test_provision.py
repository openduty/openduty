import io
import unittest
from contextlib import redirect_stdout
from unittest.mock import patch

import provision as p


class ReporterTest(unittest.TestCase):
    def setUp(self):
        output = redirect_stdout(io.StringIO())
        output.__enter__()
        self.addCleanup(output.__exit__, None, None, None)
        self.regions = ["us-east-1", "eu-west-1", "ap-south-1"]
        self.agents = [dict(id=i, state="active", stale=False, labels=dict(p.SELECTOR, region=r))
                       for i, r in enumerate(self.regions)]
        self.services, self.checks, self.pages, self.writes = [], [], [], []
        self.reads = {
            "me": dict(org_id="org", can=dict(manage=True)),
            "escalation-policies": dict(escalation_policies=[dict(id="policy", steps=[{}])]),
            "agents": dict(agents=self.agents),
            "services?archived=include": dict(services=self.services),
            "checks": dict(checks=self.checks),
            "status-pages": dict(status_pages=self.pages),
        }
        self.approvals = {slug: dict(url=f"https://{host}/", robots_allowed=True, tos_allowed=True)
                          for slug, (_, host) in p.SERVICES.items()}

    def api(self, path, body=None):
        if body is None:
            return self.reads[path]
        self.writes.append(path)
        if path == "status-pages":
            self.assertFalse(body["published"])
            self.pages.append(dict(body, id="page", components=[], posts=[], domains=[]))
            return {"id": "page"}
        if path == "services":
            self.services.append(dict(body, id=body["slug"], archived=False))
            return {"id": body["slug"]}
        if path == "checks":
            self.assertEqual(body["recovery_quorum"], 2)
            self.checks.append(dict(body, id=body["name"], enabled=True, assigned_agents=3))
            return {"matching_agents": 3}
        if path == "status-pages/page/components":
            self.pages[0]["components"].append(body)
        else:
            self.assertEqual(path, "status-pages/page/publish")
            self.pages[0].update(body)
        return {}

    def apply(self):
        p.provision(self.api, "org", "policy", set(self.regions), p.plan(self.approvals))

    def test_repeat_and_resume(self):
        self.apply()
        self.assertEqual(len(self.services), 20)
        self.assertEqual(len(self.checks), 20)
        self.assertTrue(self.pages[0]["published"])
        self.assertEqual(self.pages[0]["audience"], "public")
        self.assertEqual(len(self.pages[0]["components"]), 20)
        for check in self.checks:
            self.assertEqual(check["confirm_quorum"], 2)
            self.assertGreaterEqual(check["interval_seconds"] * .9, 120)
            self.assertEqual(check["config"], {"follow_redirects": False})
            self.assertEqual(check["agent_selector"], {"public_reporter": "true"})
        self.writes.clear()
        self.apply()
        self.assertEqual(self.writes, [])
        self.pages[0]["components"].pop()
        self.pages[0]["published"] = False
        self.apply()
        self.assertEqual(self.writes, ["status-pages/page/components", "status-pages/page/publish"])

    def test_approval(self):
        self.approvals["x"]["robots_allowed"] = False
        self.approvals["google"]["tos_allowed"] = "true"
        self.approvals["aws"]["url"] += "login"
        del self.approvals["gmail"]
        self.apply()
        self.assertEqual(len(self.services), 16)
        self.assertFalse({"x", "google", "aws", "gmail"} & {s["slug"] for s in self.services})
        with self.assertRaises(ValueError):
            p.unique_keys([("x", True), ("x", False)])

    def test_offline(self):
        with patch("provision.HTTPSConnection") as conn, patch("sys.argv", ["provision.py"]):
            p.main()
            conn.assert_not_called()

    def test_refuse_before_writes(self):
        for row, changes in [(self.agents[0], dict(stale=True)),
                             (self.agents[0], dict(labels=self.agents[1]["labels"])),
                             (self.reads["me"], dict(org_id="other"))]:
            with patch.dict(row, changes), self.assertRaises(ValueError):
                self.apply()
        self.assertEqual(self.writes, [])
        self.apply()
        self.writes.clear()
        self.checks[-1]["interval_seconds"] = 60
        with self.assertRaises(ValueError):
            self.apply()
        self.assertEqual(self.writes, [])
