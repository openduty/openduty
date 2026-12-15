package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/openduty/openduty/internal/tenancy"
)

// Custom check kinds. An agent written by anyone declares the kinds it can run; core stores the declaration, checks
// a check's options against the declared schema, draws the form from it, and hands a check only to agents that
// declared its kind. Core runs nothing a declaration says. A declaration is data: it cannot change what a built-in
// kind means (its names are namespaced as custom:<name>), and its size, depth and vocabulary are capped.

// CustomPrefix starts the kind of every custom check.
const CustomPrefix = "custom:"

// IsCustom reports whether a check kind is a custom one.
func IsCustom(kind string) bool { return strings.HasPrefix(kind, CustomPrefix) }

const (
	maxKindsPerAgent   = 10
	maxSchemaBytes     = 8 << 10
	maxSchemaProps     = 20
	maxEnumValues      = 50
	maxStringLen       = 4096
	maxDeclaredSecrets = 10
)

var (
	kindName  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	propName  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	schemaKey = map[string]bool{"type": true, "properties": true, "required": true}
	propKey   = map[string]bool{"type": true, "title": true, "description": true, "enum": true, "minimum": true, "maximum": true,
		"minLength": true, "maxLength": true, "default": true}
)

// Declaration is one custom kind as an agent declared it, already validated.
type Declaration struct {
	Name              string         `json:"name"`
	Title             string         `json:"title"`
	TargetLabel       string         `json:"target_label"`
	TargetPlaceholder string         `json:"target_placeholder"`
	Schema            map[string]any `json:"config"`
	Secrets           []string       `json:"secrets"`
}

// Kind is the check kind a declaration defines.
func (d Declaration) Kind() string { return CustomPrefix + d.Name }

// ParseDeclaration validates what an agent sent. The schema vocabulary is deliberately small: an object whose
// properties are strings, integers, numbers or booleans, with enum, range and length limits and a required list.
func ParseDeclaration(name, title, targetLabel, targetPlaceholder, schemaJSON string, secrets []string) (Declaration, error) {
	d := Declaration{Name: name, Title: strings.TrimSpace(title), TargetLabel: strings.TrimSpace(targetLabel), TargetPlaceholder: strings.TrimSpace(targetPlaceholder)}
	if !kindName.MatchString(name) {
		return d, errors.New("kind name must be lowercase letters, digits, '-' and '_', starting with a letter, at most 32 characters")
	}
	if d.Title == "" || len(d.Title) > 80 || len(d.TargetLabel) > 80 || len(d.TargetPlaceholder) > 120 {
		return d, errors.New("title is required (at most 80 characters); target label at most 80, placeholder at most 120")
	}
	for _, s := range []string{d.Title, d.TargetLabel, d.TargetPlaceholder} {
		if strings.ContainsAny(s, "\r\n\x00") {
			return d, errors.New("declaration text must be a single line")
		}
	}
	if schemaJSON == "" {
		schemaJSON = `{"type":"object","properties":{}}`
	}
	if len(schemaJSON) > maxSchemaBytes {
		return d, fmt.Errorf("config schema is larger than %d bytes", maxSchemaBytes)
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(schemaJSON), &schema); err != nil || schema == nil {
		return d, errors.New("config schema must be a JSON object")
	}
	if err := checkSchema(schema); err != nil {
		return d, err
	}
	d.Schema = schema
	if len(secrets) > maxDeclaredSecrets {
		return d, fmt.Errorf("at most %d secrets", maxDeclaredSecrets)
	}
	seen := map[string]bool{}
	for _, s := range secrets {
		if !varName.MatchString(s) || seen[s] {
			return d, fmt.Errorf("secret name %q is invalid or repeated: letters, digits and underscores, starting with a letter", s)
		}
		seen[s] = true
	}
	d.Secrets = append([]string{}, secrets...)
	return d, nil
}

func checkSchema(s map[string]any) error {
	for k := range s {
		if !schemaKey[k] {
			return fmt.Errorf("config schema: %q is not supported (use type, properties and required)", k)
		}
	}
	if t, _ := s["type"].(string); t != "object" {
		return errors.New(`config schema: type must be "object"`)
	}
	props, _ := s["properties"].(map[string]any)
	if s["properties"] != nil && props == nil {
		return errors.New("config schema: properties must be an object")
	}
	if len(props) > maxSchemaProps {
		return fmt.Errorf("config schema: at most %d properties", maxSchemaProps)
	}
	for name, v := range props {
		if !propName.MatchString(name) {
			return fmt.Errorf("config schema: property %q must be lowercase letters, digits and underscores, starting with a letter", name)
		}
		p, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("config schema: property %q must be an object", name)
		}
		if err := checkProp(name, p); err != nil {
			return err
		}
	}
	if req, ok := s["required"]; ok {
		list, isList := req.([]any)
		if !isList || len(list) > maxSchemaProps {
			return errors.New("config schema: required must be a list of property names")
		}
		for _, r := range list {
			n, isStr := r.(string)
			if _, has := props[n]; !isStr || !has {
				return fmt.Errorf("config schema: required names %v, which is not a property", r)
			}
		}
	}
	return nil
}

func checkProp(name string, p map[string]any) error {
	for k := range p {
		if !propKey[k] {
			return fmt.Errorf("config schema: %s.%s is not supported", name, k)
		}
	}
	t, _ := p["type"].(string)
	switch t {
	case "string", "integer", "number", "boolean":
	default:
		return fmt.Errorf("config schema: %s.type must be string, integer, number or boolean", name)
	}
	for _, k := range []string{"title", "description"} {
		if v, ok := p[k]; ok {
			if s, isStr := v.(string); !isStr || len(s) > 300 || strings.ContainsAny(s, "\r\n\x00") {
				return fmt.Errorf("config schema: %s.%s must be a single line of at most 300 characters", name, k)
			}
		}
	}
	for _, k := range []string{"minimum", "maximum"} {
		if v, ok := p[k]; ok {
			if _, isNum := v.(float64); !isNum || (t != "integer" && t != "number") {
				return fmt.Errorf("config schema: %s.%s needs a number and an integer or number type", name, k)
			}
		}
	}
	for _, k := range []string{"minLength", "maxLength"} {
		if v, ok := p[k]; ok {
			n, isNum := v.(float64)
			if !isNum || t != "string" || n < 0 || n > maxStringLen || n != math.Trunc(n) {
				return fmt.Errorf("config schema: %s.%s needs a whole number from 0 to %d on a string", name, k, maxStringLen)
			}
		}
	}
	if e, ok := p["enum"]; ok {
		list, isList := e.([]any)
		if !isList || len(list) == 0 || len(list) > maxEnumValues {
			return fmt.Errorf("config schema: %s.enum must list 1-%d values", name, maxEnumValues)
		}
		for _, v := range list {
			if err := checkType(name, t, v); err != nil {
				return errors.New("config schema: " + err.Error())
			}
		}
	}
	if v, ok := p["default"]; ok {
		if err := checkType(name, t, v); err != nil {
			return errors.New("config schema: default: " + err.Error())
		}
	}
	return nil
}

func checkType(name, t string, v any) error {
	switch t {
	case "string":
		if s, ok := v.(string); ok && len(s) <= maxStringLen {
			return nil
		}
		return fmt.Errorf("%s must be text of at most %d bytes", name, maxStringLen)
	case "boolean":
		if _, ok := v.(bool); ok {
			return nil
		}
		return fmt.Errorf("%s must be true or false", name)
	case "integer":
		if n, ok := v.(float64); ok && n == math.Trunc(n) && math.Abs(n) < 1<<53 {
			return nil
		}
		return fmt.Errorf("%s must be a whole number", name)
	default: // number
		if n, ok := v.(float64); ok && !math.IsInf(n, 0) && !math.IsNaN(n) {
			return nil
		}
		return fmt.Errorf("%s must be a number", name)
	}
}

// ValidateAgainst checks a check's options against a declared schema: nothing the schema does not name, every
// required option present, each of the declared type, inside its range, length and enum.
func (d Declaration) ValidateAgainst(cfg map[string]any) error {
	props, _ := d.Schema["properties"].(map[string]any)
	for k := range cfg {
		if _, ok := props[k]; !ok {
			return fmt.Errorf("config.%s is not an option for %s checks", k, d.Kind())
		}
	}
	if req, ok := d.Schema["required"].([]any); ok {
		for _, r := range req {
			if _, has := cfg[r.(string)]; !has {
				return fmt.Errorf("config.%s is required for %s checks", r, d.Kind())
			}
		}
	}
	for name, v := range cfg {
		p := props[name].(map[string]any)
		t, _ := p["type"].(string)
		if err := checkType("config."+name, t, v); err != nil {
			return err
		}
		if s, ok := v.(string); ok {
			if n, has := p["minLength"].(float64); has && float64(len([]rune(s))) < n {
				return fmt.Errorf("config.%s must be at least %v characters", name, n)
			}
			if n, has := p["maxLength"].(float64); has && float64(len([]rune(s))) > n {
				return fmt.Errorf("config.%s must be at most %v characters", name, n)
			}
		}
		if f, ok := v.(float64); ok {
			if n, has := p["minimum"].(float64); has && f < n {
				return fmt.Errorf("config.%s must be at least %v", name, n)
			}
			if n, has := p["maximum"].(float64); has && f > n {
				return fmt.Errorf("config.%s must be at most %v", name, n)
			}
		}
		if list, ok := p["enum"].([]any); ok {
			found := false
			for _, e := range list {
				if e == v {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("config.%s must be one of the values the kind lists", name)
			}
		}
	}
	return nil
}

// StoreDeclarations replaces what an agent has declared. They are kept even while the organization has custom kinds
// off (nothing reads or assigns them then), so turning them back on needs no reconnect.
func StoreDeclarations(ctx context.Context, tx tenancy.TenantTx, agentID string, decls []Declaration) error {
	if _, err := tx.Exec(ctx, `DELETE FROM agent_kind WHERE agent_id = $1::uuid`, agentID); err != nil {
		return err
	}
	for _, d := range decls {
		sch, _ := json.Marshal(d.Schema)
		if _, err := tx.Exec(ctx, `INSERT INTO agent_kind (org_id, agent_id, name, title, target_label, target_placeholder, schema_json, secrets)
		    VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7::jsonb, $8)`, tx.OrgID(), agentID, d.Name, d.Title, d.TargetLabel, d.TargetPlaceholder, sch, d.Secrets); err != nil {
			return err
		}
	}
	return nil
}

// OrgKind is a custom kind as the portal sees it: what agents of the organization offer, with how many do.
type OrgKind struct {
	Declaration
	Agents int `json:"agents"`
}

// DeclarationsFor returns the declarations of one custom kind from active agents whose labels contain selector.
func DeclarationsFor(ctx context.Context, tx tenancy.TenantTx, kind string, selector map[string]string) ([]Declaration, error) {
	sel, _ := json.Marshal(selector)
	rows, err := tx.Query(ctx, `SELECT k.name, k.title, k.target_label, k.target_placeholder, k.schema_json, k.secrets
	    FROM agent_kind k JOIN agent a ON a.id = k.agent_id AND a.org_id = k.org_id AND a.state = 'active' AND a.labels @> $2::jsonb
	   WHERE 'custom:' || k.name = $1 AND (SELECT custom_kinds_enabled FROM org WHERE id = k.org_id)`, kind, sel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Declaration
	for rows.Next() {
		var d Declaration
		var sch []byte
		if err := rows.Scan(&d.Name, &d.Title, &d.TargetLabel, &d.TargetPlaceholder, &sch, &d.Secrets); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(sch, &d.Schema); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListKinds returns every custom kind the organization's active agents offer, one entry per name. Where agents
// declared the same name differently, the most recent declaration is shown and checks are validated against all.
func ListKinds(ctx context.Context, tx tenancy.TenantTx) ([]OrgKind, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (k.name) k.name, k.title, k.target_label, k.target_placeholder, k.schema_json, k.secrets,
	       (SELECT count(*) FROM agent_kind k2 JOIN agent a2 ON a2.id = k2.agent_id AND a2.state = 'active' WHERE k2.name = k.name)
	    FROM agent_kind k JOIN agent a ON a.id = k.agent_id AND a.org_id = k.org_id AND a.state = 'active'
	   WHERE (SELECT custom_kinds_enabled FROM org WHERE id = k.org_id)
	   ORDER BY k.name, k.declared_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrgKind{}
	for rows.Next() {
		var k OrgKind
		var sch []byte
		if err := rows.Scan(&k.Name, &k.Title, &k.TargetLabel, &k.TargetPlaceholder, &sch, &k.Secrets, &k.Agents); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(sch, &k.Schema); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, rows.Err()
}
