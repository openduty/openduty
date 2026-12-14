package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type policyResource struct{ c *Client }

func newPolicy() resource.Resource { return &policyResource{} }

type stepModel struct {
	DelaySeconds types.Int64  `tfsdk:"delay_seconds"`
	TargetKind   types.String `tfsdk:"target_kind"`
	TargetID     types.String `tfsdk:"target_id"`
}

type policyModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	RepeatCount types.Int64  `tfsdk:"repeat_count"`
	Steps       []stepModel  `tfsdk:"steps"`
}

func (r *policyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_escalation_policy"
}

func (r *policyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Who is paged, in which order, and how long to wait before the next step. Changed in place: a policy that an incident was paged with can never be deleted, so it is never replaced.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Unique within the organization."},
			"repeat_count": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0),
				Description: "How many more times to run through the steps when nobody acknowledges (0 to 50).", Validators: []validator.Int64{int64validator.Between(0, 50)}},
		},
		Blocks: map[string]schema.Block{
			"steps": schema.ListNestedBlock{
				Description: "Applied in order.",
				NestedObject: schema.NestedBlockObject{Attributes: map[string]schema.Attribute{
					"delay_seconds": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0), Description: "Wait this long after the previous step.", Validators: []validator.Int64{int64validator.AtLeast(0)}},
					"target_kind":   schema.StringAttribute{Required: true, Description: "user or schedule.", Validators: []validator.String{stringvalidator.OneOf("user", "schedule")}},
					"target_id":     schema.StringAttribute{Required: true, Description: "Id of the user or schedule. People and schedules are not managed by this provider; pass their ids."},
				}},
			},
		},
	}
}

func (r *policyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = clientOf(req.ProviderData, &resp.Diagnostics)
}

type policyBody struct {
	Name        string     `json:"name"`
	RepeatCount int64      `json:"repeat_count"`
	Steps       []stepBody `json:"steps"`
}
type stepBody struct {
	DelaySeconds int64  `json:"delay_seconds"`
	TargetKind   string `json:"target_kind"`
	TargetID     string `json:"target_id"`
}

func (m policyModel) body() policyBody {
	b := policyBody{Name: m.Name.ValueString(), RepeatCount: m.RepeatCount.ValueInt64(), Steps: []stepBody{}}
	for _, s := range m.Steps {
		b.Steps = append(b.Steps, stepBody{s.DelaySeconds.ValueInt64(), s.TargetKind.ValueString(), s.TargetID.ValueString()})
	}
	return b
}

func (r *policyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m policyModel
	if resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	var out struct{ ID string }
	if err := r.c.do(ctx, "POST", "/api/v1/escalation-policies", m.body(), &out); err != nil {
		resp.Diagnostics.AddError("Could not create the escalation policy", err.Error())
		return
	}
	m.ID = types.StringValue(out.ID)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *policyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m policyModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	var l struct {
		P []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			RepeatCount int64  `json:"repeat_count"`
			Steps       []struct {
				Delay  int64  `json:"delay_seconds"`
				Kind   string `json:"target_kind"`
				Target string `json:"target_id"`
			} `json:"steps"`
		} `json:"escalation_policies"`
	}
	if err := r.c.do(ctx, "GET", "/api/v1/escalation-policies", nil, &l); err != nil {
		resp.Diagnostics.AddError("Could not read escalation policies", err.Error())
		return
	}
	for _, p := range l.P {
		if p.ID != m.ID.ValueString() {
			continue
		}
		m.Name, m.RepeatCount, m.Steps = types.StringValue(p.Name), types.Int64Value(p.RepeatCount), nil
		for _, s := range p.Steps {
			m.Steps = append(m.Steps, stepModel{types.Int64Value(s.Delay), types.StringValue(s.Kind), types.StringValue(s.Target)})
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		return
	}
	resp.State.RemoveResource(ctx) // deleted outside Terraform: plan to create it again
}

func (r *policyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, st policyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID = st.ID
	if err := r.c.do(ctx, "PUT", "/api/v1/escalation-policies/"+m.ID.ValueString(), m.body(), nil); err != nil {
		resp.Diagnostics.AddError("Could not update the escalation policy", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *policyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m policyModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.do(ctx, "DELETE", "/api/v1/escalation-policies/"+m.ID.ValueString(), nil, nil); err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Could not delete the escalation policy", err.Error()+" (a policy that a service or an incident used is kept: remove it from state with terraform state rm instead)")
	}
}

func (r *policyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
