// Package provider is the Terraform provider for OpenDuty.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type openduty struct{ version string }

// New returns the provider factory.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &openduty{version: version} }
}

type model struct {
	Endpoint types.String `tfsdk:"endpoint"`
	Token    types.String `tfsdk:"token"`
	Email    types.String `tfsdk:"email"`
	Password types.String `tfsdk:"password"`
	Org      types.String `tfsdk:"organization_id"`
}

func (p *openduty) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName, resp.Version = "openduty", p.version
}

func (p *openduty) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages services, escalation policies and HTTP checks in an OpenDuty installation. Every setting can come from an environment variable, so no credential has to appear in a configuration file.",
		Attributes: map[string]schema.Attribute{
			"endpoint":        schema.StringAttribute{Optional: true, Description: "Base URL of the server, such as https://duty.example.com. Environment: OPENDUTY_URL. Plain http is accepted only for localhost."},
			"token":           schema.StringAttribute{Optional: true, Sensitive: true, Description: "A session token of a user with the administrator role. Environment: OPENDUTY_TOKEN."},
			"email":           schema.StringAttribute{Optional: true, Description: "Email of an administrator, used with password when no token is given. Environment: OPENDUTY_EMAIL."},
			"password":        schema.StringAttribute{Optional: true, Sensitive: true, Description: "Password for email. Environment: OPENDUTY_PASSWORD."},
			"organization_id": schema.StringAttribute{Optional: true, Description: "Organization to manage when the account belongs to several. Environment: OPENDUTY_ORG."},
		},
	}
}

func pick(v types.String, env string) string {
	if !v.IsNull() && !v.IsUnknown() && v.ValueString() != "" {
		return v.ValueString()
	}
	return os.Getenv(env)
}

func (p *openduty) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m model
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, v := range map[string]types.String{"endpoint": m.Endpoint, "token": m.Token, "email": m.Email, "password": m.Password} {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Value not known yet", "The provider cannot be configured from a value that is only known after apply. Use an environment variable or a variable.")
			return
		}
	}
	endpoint, token, email, password, org := pick(m.Endpoint, "OPENDUTY_URL"), pick(m.Token, "OPENDUTY_TOKEN"), pick(m.Email, "OPENDUTY_EMAIL"), pick(m.Password, "OPENDUTY_PASSWORD"), pick(m.Org, "OPENDUTY_ORG")
	if endpoint == "" {
		resp.Diagnostics.AddError("No endpoint", "Set endpoint or the OPENDUTY_URL environment variable.")
		return
	}
	var c *Client
	var err error
	switch {
	case token != "":
		c, err = NewClient(endpoint, token, org)
	case email != "" && password != "":
		c, err = Login(ctx, endpoint, email, password, org)
	default:
		resp.Diagnostics.AddError("No credentials", "Set token (OPENDUTY_TOKEN), or email and password (OPENDUTY_EMAIL, OPENDUTY_PASSWORD).")
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Could not configure the provider", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData = c, c
}

func (p *openduty) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newPolicy, newService, newHTTPCheck}
}

func (p *openduty) DataSources(context.Context) []func() datasource.DataSource { return nil }

func clientOf(data any, diags interface{ AddError(string, string) }) *Client {
	if data == nil {
		return nil
	}
	c, ok := data.(*Client)
	if !ok {
		diags.AddError("Unexpected provider data", "The provider was not configured.")
	}
	return c
}
