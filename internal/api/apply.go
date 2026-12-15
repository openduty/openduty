package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
	"go.yaml.in/yaml/v3"
)

type desiredCheck struct {
	Service string `json:"service"`
	checkIn
}

type desiredService struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Policy      string `json:"policy"`
	AutoResolve *bool  `json:"auto_resolve"`
	Runbook     string `json:"runbook_url"`
}
type desiredConfig struct {
	Policies []policyInput    `json:"escalation_policies"`
	Services []desiredService `json:"services"`
	Checks   []desiredCheck   `json:"checks"`
}

func readConfig(r io.Reader) (*desiredConfig, error) {
	// Convert YAML through the REST representation, including float64
	// numbers inside free-form config and nested journey steps.
	dec := yaml.NewDecoder(r)
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("expected a single YAML document")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var doc desiredConfig
	jd := json.NewDecoder(bytes.NewReader(data))
	jd.DisallowUnknownFields()
	if err := jd.Decode(&doc); err != nil {
		return nil, err
	}
	if len(doc.Checks)+len(doc.Services)+len(doc.Policies) == 0 {
		return nil, errors.New("expected escalation_policies, services or checks")
	}
	seen := map[string]bool{}
	for _, p := range doc.Policies {
		if strings.TrimSpace(p.Name) == "" || len(p.Steps) == 0 || seen[p.Name] {
			return nil, fmt.Errorf("each policy needs a unique name and at least one step: %q", p.Name)
		}
		seen[p.Name] = true
	}
	clear(seen)
	for _, v := range doc.Services {
		if strings.TrimSpace(v.Name) == "" || strings.TrimSpace(v.Slug) == "" || v.Policy == "" || seen[v.Slug] {
			return nil, fmt.Errorf("each service needs a name, unique slug and policy: %q", v.Slug)
		}
		seen[v.Slug] = true
	}
	clear(seen)
	for _, c := range doc.Checks {
		if strings.TrimSpace(c.Name) == "" || c.Service == "" || c.Target == "" || c.Kind == "" {
			return nil, errors.New("each check needs name, service, kind and target")
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("duplicate check %q", c.Name)
		}
		seen[c.Name] = true
		if c.ServiceID != "" || c.Secrets != nil || c.Kind == "external" || checks.IsCustom(c.Kind) || selectsHosted(c.AgentSelector) {
			return nil, fmt.Errorf("%q: use a service slug and a built-in self-hosted check without secrets", c.Name)
		}
	}
	return &doc, nil
}

// ApplyConfig reconciles one file in a tenant transaction. Missing names
// are intentionally left alone, so several files can manage the same org.
func ApplyConfig(ctx context.Context, store *tenancy.Store, org string, r io.Reader, dry bool) ([]string, error) {
	list, err := readConfig(r)
	if err != nil {
		return nil, err
	}
	rollback := errors.New("dry run")
	var changes []string
	s := &Server{Store: store}
	err = store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		for _, p := range list.Policies {
			action, err := applyPolicy(ctx, tx, p)
			if err != nil {
				return fmt.Errorf("policy %q: %w", p.Name, err)
			}
			changes = append(changes, action+" policy "+p.Name)
		}
		for _, v := range list.Services {
			action, err := applyService(ctx, tx, v)
			if err != nil {
				return fmt.Errorf("service %q: %w", v.Slug, err)
			}
			changes = append(changes, action+" service "+v.Slug)
		}
		changed := false
		for _, c := range list.Checks {
			action, err := s.applyCheck(ctx, tx, c)
			if err != nil {
				return fmt.Errorf("check %q: %w", c.Name, err)
			}
			changed = changed || action != "unchanged"
			changes = append(changes, action+" "+c.Name)
		}
		if changed {
			if err := checks.Reconcile(ctx, tx); err != nil {
				return err
			}
		}
		if dry {
			return rollback
		}
		return nil
	})
	if err != nil && !errors.Is(err, rollback) {
		return nil, err
	}
	return changes, nil
}

func (s *Server) applyCheck(ctx context.Context, tx tenancy.TenantTx, c desiredCheck) (string, error) {
	err := tx.QueryRow(ctx, `SELECT id::text FROM service WHERE slug=$1`, c.Service).Scan(&c.ServiceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("unknown service %q", c.Service)
	}
	if err != nil {
		return "", err
	}
	var id, svc, kind string
	var protected bool
	var quorum int
	err = tx.QueryRow(ctx, `SELECT id::text,service_id::text,kind,confirm_quorum,
 secret_enc IS NOT NULL OR agent_selector_json ?| ARRAY['hosted','hosted_location']
 FROM check_def WHERE name=$1 FOR UPDATE`, c.Name).Scan(&id, &svc, &kind, &quorum, &protected)
	if err == nil {
		if protected || svc != c.ServiceID || kind != c.Kind {
			return "", errors.New("existing check has credentials, hosted locations, or a different service or kind")
		}
		if c.ConfirmQuorum == nil {
			c.ConfirmQuorum = &quorum
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	_, status, err := s.saveCheck(ctx, tx, c.checkIn, id)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusCreated:
		return "create", nil
	case http.StatusNotModified:
		return "unchanged", nil
	default:
		return "update", nil
	}
}

func applyPolicy(ctx context.Context, tx tenancy.TenantTx, p policyInput) (string, error) {
	var id string
	var same bool
	normalizeTargets(p)
	steps, err := json.Marshal(p.Steps)
	if err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT id::text,repeat_count=$2 AND
    (SELECT jsonb_agg(jsonb_build_object('delay_seconds',delay_seconds,'target_kind',target_kind,'target_id',target_id,'additional_targets',additional_targets,'routing',routing) ORDER BY step_index)
     FROM escalation_step WHERE policy_id=p.id) IS NOT DISTINCT FROM $3::jsonb
    FROM escalation_policy p WHERE name=$1 FOR UPDATE`, p.Name, p.RepeatCount, steps).Scan(&id, &same)
	action := "update"
	if errors.Is(err, pgx.ErrNoRows) {
		action = "create"
		err = tx.QueryRow(ctx, `INSERT INTO escalation_policy(org_id,name) VALUES($1::uuid,$2) RETURNING id::text`, tx.OrgID(), p.Name).Scan(&id)
	}
	if err != nil {
		return "", err
	}
	if same {
		return "unchanged", nil
	}
	_, _, err = replacePolicy(ctx, tx, "cli:apply", id, p)
	return action, err
}

func applyService(ctx context.Context, tx tenancy.TenantTx, v desiredService) (string, error) {
	if err := validateRunbookURL(v.Runbook); err != nil {
		return "", err
	}
	var policy string
	err := tx.QueryRow(ctx, `SELECT id::text FROM escalation_policy WHERE name=$1`, v.Policy).Scan(&policy)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("unknown policy %q", v.Policy)
	}
	if err != nil {
		return "", err
	}
	auto := v.AutoResolve == nil || *v.AutoResolve
	var id string
	var archived bool
	err = tx.QueryRow(ctx, `SELECT id::text,archived_at IS NOT NULL FROM service WHERE slug=$1 FOR UPDATE`, v.Slug).Scan(&id, &archived)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `INSERT INTO service(org_id,slug,name,escalation_policy_id,auto_resolve,runbook_url)
 VALUES($1::uuid,$2,$3,$4::uuid,$5,$6)`, tx.OrgID(), v.Slug, v.Name, policy, auto, nilIfEmpty(v.Runbook))
		return "create", err
	}
	if err != nil {
		return "", err
	}
	if archived {
		return "", errors.New("service is archived")
	}
	tag, err := tx.Exec(ctx, `UPDATE service SET name=$2,escalation_policy_id=$3::uuid,auto_resolve=$4,runbook_url=$5
 WHERE id=$1::uuid AND (name,escalation_policy_id,auto_resolve,runbook_url) IS DISTINCT FROM ($2,$3::uuid,$4,$5)`, id, v.Name, policy, auto, nilIfEmpty(v.Runbook))
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "unchanged", nil
	}
	return "update", nil
}
