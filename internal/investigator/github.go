package investigator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

// GitHub lists the latest deployments of repositories an operator named. The repository is never taken from model
// text: it is looked up from the incident's service in the operator's own mapping.
type GitHub struct {
	api   *readOnly
	Repos map[string]string // service name -> owner/repo
}

func NewGitHub(base, token string, repos map[string]string, client *http.Client) (*GitHub, error) {
	if base == "" {
		base = "https://api.github.com"
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	h.Set("X-GitHub-Api-Version", "2022-11-28")
	r, err := newReadOnly(base, h, client)
	if err != nil {
		return nil, err
	}
	for svc, repo := range repos {
		if len(strings.Split(repo, "/")) != 2 || !safeName.MatchString(strings.ReplaceAll(repo, "/", "_")) {
			return nil, fmt.Errorf("repository for %q must look like owner/name", svc)
		}
	}
	return &GitHub{api: r, Repos: repos}, nil
}

func (g *GitHub) Tools() []Tool {
	return []Tool{{Name: "github_deployments", Desc: "The latest deployments of the repository mapped to this incident's service", Args: map[string]string{}}}
}

// For reads the incident's service from the call's hidden "service" argument, set by the runner, not the model.
func (g *GitHub) Call(ctx context.Context, c Call, at time.Time) (Finding, error) {
	repo := g.Repos[c.Args["_service"]]
	if repo == "" {
		return Finding{}, fmt.Errorf("no repository is mapped to this service")
	}
	f := Finding{Title: "Recent deployments of " + repo, Source: "github", Query: "GET /repos/" + repo + "/deployments"}
	body, err := g.api.get(ctx, "/repos/"+repo+"/deployments", url.Values{"per_page": {"5"}})
	if err != nil {
		return f, err
	}
	var out []struct {
		SHA         string    `json:"sha"`
		Ref         string    `json:"ref"`
		Environment string    `json:"environment"`
		Description string    `json:"description"`
		CreatedAt   time.Time `json:"created_at"`
		Creator     struct{ Login string }
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return f, fmt.Errorf("the answer was not understood")
	}
	if len(out) == 0 {
		f.Text = "no deployments"
		return f, nil
	}
	var lines []string
	for _, d := range out {
		sha := d.SHA
		if len(sha) > 7 {
			sha = sha[:7]
		}
		rel := "before"
		if d.CreatedAt.After(at) {
			rel = "after"
		}
		lines = append(lines, fmt.Sprintf("%s %s to %s by %s (%s the incident started): %s", d.CreatedAt.UTC().Format("2006-01-02 15:04"), sha+" "+d.Ref, d.Environment, d.Creator.Login, rel, shorten(oneLine(d.Description), 120)))
	}
	f.Text = redact.String(strings.Join(lines, "\n"))
	if g.api.base.Host == "api.github.com" {
		f.Link = "https://github.com/" + repo + "/deployments"
	}
	return f, nil
}
