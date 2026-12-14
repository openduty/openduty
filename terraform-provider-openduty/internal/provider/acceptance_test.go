package provider

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// These tests run a real terraform against a disposable OpenDuty server. They are skipped unless TF_ACC=1;
// scripts/acceptance.sh starts the server and sets OPENDUTY_URL, OPENDUTY_EMAIL and OPENDUTY_PASSWORD.

var factories = map[string]func() (tfprotov6.ProviderServer, error){
	"openduty": providerserver.NewProtocol6WithError(New("test")()),
}

func admin(t *testing.T) (*Client, string) {
	t.Helper()
	c, err := Login(context.Background(), os.Getenv("OPENDUTY_URL"), os.Getenv("OPENDUTY_EMAIL"), os.Getenv("OPENDUTY_PASSWORD"), "")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Members []struct{ ID, Email string } `json:"members"`
	}
	if err := c.do(context.Background(), "GET", "/api/v1/members", nil, &m); err != nil {
		t.Fatal(err)
	}
	for _, x := range m.Members {
		if strings.EqualFold(x.Email, os.Getenv("OPENDUTY_EMAIL")) {
			return c, x.ID
		}
	}
	t.Fatal("the signed-in user is not listed")
	return nil, ""
}

func accName(t *testing.T) string {
	return fmt.Sprintf("tfacc-%s-%d", strings.ToLower(regexp.MustCompile(`\W`).ReplaceAllString(t.Name(), "")[:12]), os.Getpid())
}

// world is everything the account can see: used to prove an unrelated object is neither touched nor removed.
type world struct {
	Policies []struct {
		ID, Name string
		Steps    []any
	} `json:"escalation_policies"`
	Services []struct{ ID, Name string } `json:"services"`
	Checks   []struct {
		ID, Name string
		Interval int `json:"interval_seconds"`
	} `json:"checks"`
}

func snapshot(t *testing.T, c *Client) world {
	t.Helper()
	var w world
	for path, into := range map[string]any{"/api/v1/escalation-policies": &w, "/api/v1/services?archived=include": &w, "/api/v1/checks": &w} {
		if err := c.do(context.Background(), "GET", path, nil, into); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func policyHCL(name, extra string, user string) string {
	return fmt.Sprintf(`
resource "openduty_escalation_policy" "p" {
  name         = %q
  repeat_count = 1
  steps {
    target_kind = "user"
    target_id   = %q
  }
  %s
}
`, name, user, extra)
}

func TestAccThePolicyServiceAndCheckLifecycle(t *testing.T) {
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 (scripts/acceptance.sh does) to run against a disposable server")
	}
	c, user := admin(t)
	n := accName(t)

	// An unrelated policy, service and check made outside Terraform: they must survive everything below.
	var bp, bs, bc struct{ ID string }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	must(c.do(ctx, "POST", "/api/v1/escalation-policies", map[string]any{"name": n + "-bystander", "steps": []map[string]any{{"delay_seconds": 0, "target_kind": "user", "target_id": user}}}, &bp))
	must(c.do(ctx, "POST", "/api/v1/services", map[string]any{"name": n + "-bystander", "slug": n + "-by", "escalation_policy_id": bp.ID}, &bs))
	must(c.do(ctx, "POST", "/api/v1/checks", map[string]any{"service_id": bs.ID, "name": n + "-bystander", "kind": "http", "target": "https://example.com/by", "interval_seconds": 300}, &bc))
	t.Cleanup(func() {
		_ = c.do(ctx, "DELETE", "/api/v1/checks/"+bc.ID, nil, nil)
		_ = c.do(ctx, "DELETE", "/api/v1/services/"+bs.ID, nil, nil)
		_ = c.do(ctx, "DELETE", "/api/v1/escalation-policies/"+bp.ID, nil, nil)
	})

	cfg := func(policyName, svcName, policyExtra string, interval int, method string, enabled bool) string {
		return policyHCL(policyName, policyExtra, user) + fmt.Sprintf(`
resource "openduty_service" "s" {
  name                 = %q
  slug                 = %q
  escalation_policy_id = openduty_escalation_policy.p.id
  runbook_url          = "https://runbooks.example.com/s"
}

resource "openduty_http_check" "c" {
  service_id       = openduty_service.s.id
  name             = %q
  target           = "https://example.com/health"
  interval_seconds = %d
  method           = %q
  enabled          = %t
}
`, svcName, n+"-s", n+"-check", interval, method, enabled)
	}
	base := cfg(n+"-policy", n+"-svc", "", 60, "GET", true)

	exists := func(kind, name string, want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			w := snapshot(t, c)
			found := false
			switch kind {
			case "policy":
				for _, x := range w.Policies {
					found = found || x.Name == name
				}
			case "service":
				for _, x := range w.Services {
					found = found || x.Name == name
				}
			case "check":
				for _, x := range w.Checks {
					found = found || x.Name == name
				}
			}
			if found != want {
				return fmt.Errorf("%s %q present=%v, want %v", kind, name, found, want)
			}
			return nil
		}
	}
	bystandersIntact := func(*terraform.State) error {
		after := snapshot(t, c)
		for _, id := range []string{bp.ID, bs.ID, bc.ID} {
			if !strings.Contains(fmt.Sprint(after), id) {
				return fmt.Errorf("an unrelated object %s is gone", id)
			}
		}
		for _, x := range after.Checks {
			if x.ID == bc.ID && x.Interval != 300 {
				return fmt.Errorf("an unrelated check was changed to %d seconds", x.Interval)
			}
		}
		return nil
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: func(s *terraform.State) error {
			for _, f := range []resource.TestCheckFunc{exists("policy", n+"-policy2", false), exists("service", n+"-svc2", false), exists("check", n+"-check", false), bystandersIntact} {
				if err := f(s); err != nil {
					return err
				}
			}
			return nil
		},
		Steps: []resource.TestStep{
			{ // create; the harness then plans again and fails unless that second plan is empty
				Config: base,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("openduty_service.s", "id"),
					resource.TestCheckResourceAttrSet("openduty_service.s", "ingest_token"),
					resource.TestCheckResourceAttr("openduty_escalation_policy.p", "steps.#", "1"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "interval_seconds", "60"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "timeout_seconds", "10"),
					resource.TestCheckNoResourceAttr("openduty_http_check.c", "keyword"),
					exists("policy", n+"-policy", true), exists("service", n+"-svc", true), exists("check", n+"-check", true),
					bystandersIntact),
			},
			{Config: base, PlanOnly: true}, // an empty second plan, stated outright
			{ // import each by id and compare every attribute; the ingest token is shown only once, so an import cannot know it
				ResourceName: "openduty_escalation_policy.p", ImportState: true, ImportStateVerify: true, Config: base,
			},
			{ResourceName: "openduty_service.s", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"ingest_token"}, Config: base},
			{ResourceName: "openduty_http_check.c", ImportState: true, ImportStateVerify: true, Config: base},
			{ // drift: someone renames the service and changes the check's interval outside Terraform
				PreConfig: func() {
					var sv struct{ Services []struct{ ID, Name string } }
					must(c.do(ctx, "GET", "/api/v1/services", nil, &sv))
					for _, s := range sv.Services {
						if s.Name == n+"-svc" {
							must(c.do(ctx, "PATCH", "/api/v1/services/"+s.ID, map[string]any{"name": n + "-hand-edited"}, nil))
						}
					}
					w := snapshot(t, c)
					for _, ch := range w.Checks {
						if ch.Name == n+"-check" {
							must(c.do(ctx, "PATCH", "/api/v1/checks/"+ch.ID, map[string]any{"interval_seconds": 120}, nil))
						}
					}
				},
				Config: base, PlanOnly: true, ExpectNonEmptyPlan: true,
			},
			{ // applying the configuration puts both back
				Config: base,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openduty_service.s", "name", n+"-svc"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "interval_seconds", "60"),
					exists("service", n+"-hand-edited", false)),
			},
			{ // update in place: rename the policy and add a step, rename the service, change the check, disable it
				Config: cfg(n+"-policy2", n+"-svc2", fmt.Sprintf(`steps {
    delay_seconds = 600
    target_kind   = "user"
    target_id     = %q
  }`, user), 300, "HEAD", false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openduty_escalation_policy.p", "steps.#", "2"),
					resource.TestCheckResourceAttr("openduty_escalation_policy.p", "steps.1.delay_seconds", "600"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "interval_seconds", "300"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "method", "HEAD"),
					resource.TestCheckResourceAttr("openduty_http_check.c", "enabled", "false"),
					exists("policy", n+"-policy2", true), exists("policy", n+"-policy", false),
					exists("service", n+"-svc2", true), exists("service", n+"-svc", false),
					bystandersIntact),
			},
			{ // everything deleted by hand (check, then service, then policy) is created again
				PreConfig: func() {
					w := snapshot(t, c)
					for _, ch := range w.Checks {
						if ch.Name == n+"-check" {
							must(c.do(ctx, "DELETE", "/api/v1/checks/"+ch.ID, nil, nil))
						}
					}
					for _, sv := range w.Services {
						if sv.Name == n+"-svc2" {
							must(c.do(ctx, "DELETE", "/api/v1/services/"+sv.ID, nil, nil))
						}
					}
					for _, p := range w.Policies {
						if p.Name == n+"-policy2" {
							must(c.do(ctx, "DELETE", "/api/v1/escalation-policies/"+p.ID, nil, nil))
						}
					}
				},
				Config: cfg(n+"-policy2", n+"-svc2", fmt.Sprintf(`steps {
    delay_seconds = 600
    target_kind   = "user"
    target_id     = %q
  }`, user), 300, "HEAD", false),
				Check: resource.ComposeAggregateTestCheckFunc(exists("policy", n+"-policy2", true), exists("service", n+"-svc2", true), exists("check", n+"-check", true), bystandersIntact),
			},
			{ // a replacement-forcing change (the check's URL) is announced as one
				Config: strings.Replace(cfg(n+"-policy2", n+"-svc2", fmt.Sprintf(`steps {
    delay_seconds = 600
    target_kind   = "user"
    target_id     = %q
  }`, user), 300, "HEAD", false), "https://example.com/health", "https://example.com/other", 1),
				Check: resource.TestCheckResourceAttr("openduty_http_check.c", "target", "https://example.com/other"),
			},
			{ // the server's own refusal reaches the plan, in the server's words
				Config:      strings.Replace(cfg(n+"-policy2", n+"-svc2", "", 60, "GET", true), "https://example.com/health", "ftp://example.com/x", 1),
				ExpectError: regexp.MustCompile(`http\(s\) URL`),
			},
		},
	})
}

func TestAccAWrongPasswordIsRefusedInPlainWords(t *testing.T) {
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1")
	}
	t.Setenv("OPENDUTY_PASSWORD", "wrong-password-value")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      `resource "openduty_escalation_policy" "p" {` + "\n" + `name = "x"` + "\n" + `steps {` + "\n" + `target_kind = "user"` + "\n" + `target_id = "00000000-0000-4000-8000-000000000000"` + "\n" + `}` + "\n" + `}`,
			ExpectError: regexp.MustCompile(`(?s)^[^\n]*sign-in was refused|sign-in was refused`),
		}},
	})
}
