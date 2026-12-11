package provider

// lakehousebox_agent: one hosted agent, the whole definition a person gives `lhbox agent create` (research/47; GET, POST,
// PATCH and DELETE /v1/agents): its prompt and model, the catalogs it reads and the tables it appends to, what starts it
// (a schedule, a commit to a table it watches), its memory, its limits, what it may do (email its owner, publish
// artifacts, fetch web hosts), its label and whether it is paused. An attribute left out of the configuration is the
// agent's own (kept as it is, never sent); an empty value clears it. Every change carries the version the plan read
// (if_version), so a change made meanwhile on the account page is never overwritten: the apply stops with
// version_conflict. A person's integrations and web keys are not managed here: they are attached by that person.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type agentAPI struct {
	AgentID      string   `json:"agent_id"`
	Name         string   `json:"name"`
	OrgID        string   `json:"org_id"`
	Version      string   `json:"version"`
	Prompt       string   `json:"prompt"`
	Model        string   `json:"model"`
	Read         []string `json:"read"`
	Write        []string `json:"write"`
	OnCommit     []string `json:"on_commit"`
	OnCommitIf   *string  `json:"on_commit_if"`
	StateKeys    []string `json:"state_keys"`
	NotifyOwner  bool     `json:"notify_owner"`
	Artifacts    bool     `json:"artifacts"`
	RunSeconds   int64    `json:"run_seconds"`
	MaxToolCalls *int64   `json:"max_tool_calls"`
	Template     string   `json:"template"`
	Paused       bool     `json:"paused"`
	Schedule     *struct {
		Cron string `json:"cron"`
		TZ   string `json:"tz"`
	} `json:"schedule"`
	Memory *struct {
		Topics []string `json:"topics"`
	} `json:"memory"`
	Web *struct {
		AllowHosts  []string `json:"allow_hosts"`
		Credentials []struct {
			Host          string `json:"host"`
			IntegrationID string `json:"integration_id"`
		} `json:"credentials"`
	} `json:"web"`
}

type agentModel struct {
	ID           types.String `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	Org          types.String `tfsdk:"org"`
	Version      types.String `tfsdk:"version"`
	Prompt       types.String `tfsdk:"prompt"`
	Model        types.String `tfsdk:"model"`
	Read         types.Set    `tfsdk:"read"`
	Write        types.Set    `tfsdk:"write"`
	Schedule     types.String `tfsdk:"schedule"`
	Timezone     types.String `tfsdk:"timezone"`
	OnCommit     types.Set    `tfsdk:"on_commit"`
	OnCommitIf   types.String `tfsdk:"on_commit_if"`
	MemoryTopics types.List   `tfsdk:"memory_topics"`
	StateKeys    types.Set    `tfsdk:"state_keys"`
	NotifyOwner  types.Bool   `tfsdk:"notify_owner"`
	Artifacts    types.Bool   `tfsdk:"artifacts"`
	RunSeconds   types.Int64  `tfsdk:"run_seconds"`
	MaxToolCalls types.Int64  `tfsdk:"max_tool_calls"`
	Template     types.String `tfsdk:"template"`
	Paused       types.Bool   `tfsdk:"paused"`
	AllowHosts   types.Set    `tfsdk:"allow_hosts"`
}

type agentResource struct{ c *Client }

func newAgentResource() resource.Resource { return &agentResource{} }

func (r *agentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agent"
}

func (r *agentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keepS := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	keepB := []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}
	keepI := []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}
	keepSet := []planmodifier.Set{setplanmodifier.UseStateForUnknown()}
	optStr := func(d string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true, Description: d, PlanModifiers: keepS}
	}
	optSet := func(d string) schema.SetAttribute {
		return schema.SetAttribute{Optional: true, Computed: true, ElementType: types.StringType, Description: d, PlanModifiers: keepSet}
	}
	resp.Schema = schema.Schema{
		Description: "A hosted agent: a prompt LakehouseBox runs next to the data, on a schedule, when a table it watches " +
			"changes, or on demand. An attribute left out is the agent's own (kept, never sent); an empty value clears it. " +
			"Each change carries the version the plan read, so a change made meanwhile elsewhere stops the apply " +
			"(version_conflict) instead of being overwritten. Destroying it stops the agent for good; its runs stay as history.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, Description: "The agent's id.", PlanModifiers: keepS},
			"name": schema.StringAttribute{Required: true, Description: "Lowercase letters, digits and _.", PlanModifiers: replaceStr},
			// no RequiresReplace here: ModifyPlan decides (orgReplaces), since an imported agent's state holds no organisation
			// and the same organisation may be spelled by its id or its handle: neither may delete the agent
			"org":     schema.StringAttribute{Optional: true, Description: "The organisation (id or handle), when the key's person is in several."},
			"version": schema.StringAttribute{Computed: true, Description: "The definition's version (changes with every change)."},
			// required on create (Create refuses without it); optional+computed only so that a plan may keep the stored
			// text while the configuration's differs from it in white space alone (an import of an agent whose prompt
			// is read with file(), which ends in a newline the API does not keep)
			"prompt": schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{sameTrimmed},
				Description: "Required. What the agent does (file(\"agents/x.md\") keeps it in a file); leading and trailing white space carry no meaning."},
			"model": optStr("A provided model (lhbox agent models); default: the organisation's."),
			"read":  optSet("The catalogs it reads, by name: its grants become exactly these."),
			"write": optSet("The tables it may append rows to (catalog.namespace.table), in catalogs it reads."),
			"schedule": schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(),
				sameMeaning{same: func(a, b string) bool { return cronNorm(a) == cronNorm(b) }, what: "the stored cron while it is the same schedule"}},
				Description: "Five cron fields (\"0 8 * * 1\"), at most hourly; \"\" removes the schedule."},
			"timezone":      optStr("The schedule's time zone (Europe/Madrid); UTC when left out."),
			"on_commit":     optSet("Tables (catalog.namespace.table) whose new snapshots start it, at most hourly; [] stops."),
			"on_commit_if":  schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), sameTrimmed}, Description: "With on_commit: a read-only SQL whose first column must be true for it to run; \"\" removes it."},
			"memory_topics": schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType, Description: "Memory topics it keeps notes in (up to 12); [] removes its memory.", PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
			"state_keys":    optSet("Small values it may remember between runs."),
			"notify_owner":  schema.BoolAttribute{Optional: true, Computed: true, Description: "It may email its owner once per run.", PlanModifiers: keepB},
			"artifacts":     schema.BoolAttribute{Optional: true, Computed: true, Description: "It may publish artifacts (pages for people).", PlanModifiers: keepB},
			"run_seconds":   schema.Int64Attribute{Optional: true, Computed: true, Description: "One run's wall time (at most the organisation's limit).", PlanModifiers: keepI},
			"max_tool_calls": schema.Int64Attribute{Optional: true, Computed: true, Description: "Tool calls one run may make (at most the organisation's limit).",
				PlanModifiers: keepI},
			"template":    optStr("A label for spending and health (report, watch, intake, data_quality, custom…): it grants nothing."),
			"paused":      schema.BoolAttribute{Optional: true, Computed: true, Description: "Paused: it does not run.", PlanModifiers: keepB},
			"allow_hosts": optSet("Web hosts it may fetch (https GET); [] removes them. Their keys are attached by a person."),
		},
	}
}

// orgReplaces: `org` replaces the agent only when the state names an organisation and the configuration another one
// (or none). A state without one (an import, which cannot know how the configuration spells it) takes the
// configuration's in place, once ownOrg has checked it is the agent's own; the same organisation by its id or its
// handle is no replacement. Decided in ModifyPlan, not by a schema plan modifier: it needs the API.
func (r *agentResource) orgReplaces(ctx context.Context, plan, state *agentModel) (bool, error) {
	if state.Org.IsNull() || plan.Org.IsUnknown() || plan.Org.Equal(state.Org) {
		return false, nil
	}
	if plan.Org.IsNull() || r.c == nil {
		return true, nil
	}
	was, err := r.c.orgID(ctx, state.Org.ValueString())
	if err != nil {
		return false, err
	}
	now, err := r.c.orgID(ctx, plan.Org.ValueString())
	return was != now, err
}

// ownOrg: an organisation the configuration gives an agent that has none in the state (imported) must be the agent's
// own. Anything else is an error: adopting it would record an organisation the agent is not in.
func (r *agentResource) ownOrg(ctx context.Context, plan, state *agentModel) error {
	if r.c == nil || !state.Org.IsNull() || !known(plan.Org) || plan.Org.ValueString() == "" {
		return nil
	}
	want, err := r.c.orgID(ctx, plan.Org.ValueString())
	if err != nil {
		return err
	}
	a, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		return err
	}
	if a.OrgID == "" || !strings.EqualFold(a.OrgID, want) {
		return fmt.Errorf("agent %s is in organisation %s, not %s (%s): set org to its own organisation, or leave it out",
			state.Name.ValueString(), a.OrgID, plan.Org.ValueString(), want)
	}
	return nil
}

// ModifyPlan: the version is the state's while the plan changes nothing else (a computed version planned unknown on
// every plan would show every agent as changing), and unknown when something does (the API answers a new one).
func (r *agentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state agentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.ownOrg(ctx, &plan, &state)
	if err == nil {
		var replace bool
		if replace, err = r.orgReplaces(ctx, &plan, &state); replace {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root("org"))
		}
	}
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("org"), "LakehouseBox: agent "+state.Name.ValueString(), err.Error())
		return
	}
	// the API keeps a condition only while the agent watches a table: emptying on_commit clears an unmanaged on_commit_if
	var cfgIf types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("on_commit_if"), &cfgIf)...)
	if known(plan.OnCommit) && len(setStrings(ctx, plan.OnCommit)) == 0 && cfgIf.IsNull() && plan.OnCommitIf.ValueString() != "" {
		plan.OnCommitIf = types.StringValue("")
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("on_commit_if"), plan.OnCommitIf)...)
	}
	// the version is the state's only when every planned value is known and none changes; else the API answers a new one
	unknown := false
	for _, v := range []attr.Value{plan.Prompt, plan.Model, plan.Read, plan.Write, plan.Schedule, plan.Timezone, plan.OnCommit,
		plan.OnCommitIf, plan.MemoryTopics, plan.StateKeys, plan.NotifyOwner, plan.Artifacts, plan.RunSeconds,
		plan.MaxToolCalls, plan.Template, plan.Paused, plan.AllowHosts} {
		unknown = unknown || v.IsUnknown()
	}
	if !unknown && len(plan.body(ctx, &state)) == 0 && plan.Name.Equal(state.Name) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("version"), state.Version)...)
	}
}

func (r *agentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configure(req, resp)
}

func setStrings(ctx context.Context, s types.Set) []string {
	out := []string{}
	if s.IsNull() || s.IsUnknown() {
		return out
	}
	s.ElementsAs(ctx, &out, false)
	sort.Strings(out)
	return out
}

func listStrings(ctx context.Context, l types.List) []string {
	out := []string{}
	if l.IsNull() || l.IsUnknown() {
		return out
	}
	l.ElementsAs(ctx, &out, false)
	return out
}

func setOf(ctx context.Context, v []string) types.Set {
	s, _ := types.SetValueFrom(ctx, types.StringType, append([]string{}, v...))
	return s
}

func known(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// cron as the API keeps it: fields separated by one space (so `0  8 * * 1` plans no change)
func cronNorm(s string) string { return strings.Join(strings.Fields(s), " ") }

// body: what the plan sets, as the API takes it. `prev` (nil on create) is the state: on an update only what changed is
// sent, so an attribute the configuration does not manage is never written back.
func (m *agentModel) body(ctx context.Context, prev *agentModel) map[string]any {
	b := map[string]any{}
	changed := func(a, p attr.Value) bool { return prev == nil || !a.Equal(p) }
	str := func(v types.String, p types.String, key string, emptyIsNull bool) {
		if known(v) && changed(v, p) {
			if emptyIsNull && v.ValueString() == "" {
				b[key] = nil
			} else {
				b[key] = v.ValueString()
			}
		}
	}
	var pp agentModel
	if prev != nil {
		pp = *prev
	}
	if known(m.Prompt) && (prev == nil || strings.TrimSpace(m.Prompt.ValueString()) != strings.TrimSpace(pp.Prompt.ValueString())) {
		b["prompt"] = m.Prompt.ValueString()
	}
	str(m.Model, pp.Model, "model", false)
	str(m.Template, pp.Template, "template", false)
	str(m.OnCommitIf, pp.OnCommitIf, "on_commit_if", true)
	if known(m.Read) && changed(m.Read, pp.Read) || prev == nil {
		b["read"] = setStrings(ctx, m.Read) // a new agent always names its grants, [] when none
	}
	for _, s := range []struct {
		v, p types.Set
		key  string
	}{{m.Write, pp.Write, "write"}, {m.OnCommit, pp.OnCommit, "on_commit"}, {m.StateKeys, pp.StateKeys, "state_keys"}} {
		if known(s.v) && changed(s.v, s.p) {
			b[s.key] = setStrings(ctx, s.v)
		}
	}
	if known(m.MemoryTopics) && changed(m.MemoryTopics, pp.MemoryTopics) {
		if t := listStrings(ctx, m.MemoryTopics); len(t) > 0 {
			b["memory"] = map[string]any{"topics": t}
		} else {
			b["memory"] = nil
		}
	}
	for _, s := range []struct {
		v, p types.Bool
		key  string
	}{{m.NotifyOwner, pp.NotifyOwner, "notify_owner"}, {m.Artifacts, pp.Artifacts, "artifacts"}, {m.Paused, pp.Paused, "paused"}} {
		if known(s.v) && changed(s.v, s.p) {
			b[s.key] = s.v.ValueBool()
		}
	}
	for _, s := range []struct {
		v, p types.Int64
		key  string
	}{{m.RunSeconds, pp.RunSeconds, "run_seconds"}, {m.MaxToolCalls, pp.MaxToolCalls, "max_tool_calls"}} {
		if known(s.v) && changed(s.v, s.p) {
			b[s.key] = s.v.ValueInt64()
		}
	}
	// the schedule is replaced whole: its cron and its time zone go together
	if known(m.Schedule) && (changed(m.Schedule, pp.Schedule) || known(m.Timezone) && changed(m.Timezone, pp.Timezone)) {
		if cronNorm(m.Schedule.ValueString()) == "" {
			b["schedule"] = nil
		} else {
			tz := "UTC"
			if known(m.Timezone) && m.Timezone.ValueString() != "" {
				tz = m.Timezone.ValueString()
			}
			b["schedule"] = map[string]any{"cron": cronNorm(m.Schedule.ValueString()), "tz": tz}
		}
	}
	if known(m.AllowHosts) && changed(m.AllowHosts, pp.AllowHosts) {
		if h := setStrings(ctx, m.AllowHosts); len(h) > 0 {
			b["web"] = map[string]any{"allow_hosts": h}
		} else {
			b["web"] = nil
		}
	}
	return b
}

// fill: the agent as the API answers it, keeping the configuration's spelling where it means the same (a prompt read
// from a file with a trailing newline, a cron with two spaces)
func (m *agentModel) fill(ctx context.Context, a *agentAPI) {
	m.ID, m.Name, m.Version = types.StringValue(a.AgentID), types.StringValue(a.Name), types.StringValue(a.Version)
	if !known(m.Prompt) || strings.TrimSpace(m.Prompt.ValueString()) != strings.TrimSpace(a.Prompt) {
		m.Prompt = types.StringValue(a.Prompt)
	}
	m.Model, m.Template = types.StringValue(a.Model), types.StringValue(a.Template)
	m.Read, m.Write, m.OnCommit, m.StateKeys = setOf(ctx, a.Read), setOf(ctx, a.Write), setOf(ctx, a.OnCommit), setOf(ctx, a.StateKeys)
	if a.OnCommitIf != nil && *a.OnCommitIf != "" {
		if strings.TrimSpace(m.OnCommitIf.ValueString()) != strings.TrimSpace(*a.OnCommitIf) {
			m.OnCommitIf = types.StringValue(*a.OnCommitIf)
		}
	} else {
		m.OnCommitIf = types.StringValue("")
	}
	topics := []string{}
	if a.Memory != nil {
		topics = append(topics, a.Memory.Topics...)
	}
	m.MemoryTopics, _ = types.ListValueFrom(ctx, types.StringType, topics)
	m.NotifyOwner, m.Artifacts, m.Paused = types.BoolValue(a.NotifyOwner), types.BoolValue(a.Artifacts), types.BoolValue(a.Paused)
	m.RunSeconds = types.Int64Value(a.RunSeconds)
	if a.MaxToolCalls != nil {
		m.MaxToolCalls = types.Int64Value(*a.MaxToolCalls)
	} else if !known(m.MaxToolCalls) {
		m.MaxToolCalls = types.Int64Null()
	}
	if a.Schedule != nil {
		if cronNorm(m.Schedule.ValueString()) != a.Schedule.Cron {
			m.Schedule = types.StringValue(a.Schedule.Cron)
		}
		if !(known(m.Timezone) && m.Timezone.ValueString() == "" && a.Schedule.TZ == "UTC") {
			m.Timezone = types.StringValue(a.Schedule.TZ)
		}
	} else {
		m.Schedule = types.StringValue("")
		if !known(m.Timezone) {
			m.Timezone = types.StringValue("")
		}
	}
	hosts := []string{}
	if a.Web != nil {
		hosts = a.Web.AllowHosts
	}
	m.AllowHosts = setOf(ctx, hosts)
}

func (r *agentResource) get(ctx context.Context, ref string) (*agentAPI, error) {
	var a agentAPI
	err := r.c.Do(ctx, "GET", "/v1/agents/"+ref, nil, nil, &a)
	return &a, err
}

func (r *agentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m agentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !known(m.Prompt) || strings.TrimSpace(m.Prompt.ValueString()) == "" {
		resp.Diagnostics.AddError("LakehouseBox: agent "+m.Name.ValueString(), "prompt is required: what the agent does")
		return
	}
	b := m.body(ctx, nil)
	b["name"] = m.Name.ValueString()
	if known(m.Org) && m.Org.ValueString() != "" {
		// POST /v1/agents takes the organisation's id only (a handle answers org_not_found): a handle is looked up first
		id, err := r.c.orgID(ctx, m.Org.ValueString())
		if err != nil {
			apiErr(&resp.Diagnostics, "create agent "+m.Name.ValueString(), err)
			return
		}
		b["org_id"] = id
	}
	if s, ok := b["schedule"]; ok && s == nil {
		delete(b, "schedule") // "" on a new agent: no schedule to remove
	}
	if w, ok := b["web"]; ok && w == nil {
		delete(b, "web")
	}
	if v, ok := b["memory"]; ok && v == nil {
		delete(b, "memory")
	}
	if v, ok := b["on_commit_if"]; ok && v == nil {
		delete(b, "on_commit_if")
	}
	pause, setPause := b["paused"].(bool) // not a field of a new agent (CREATE_FIELDS): set after it is made
	delete(b, "paused")
	var created agentAPI
	if err := r.c.Do(ctx, "POST", "/v1/agents", nil, b, &created); err != nil {
		apiErr(&resp.Diagnostics, "create agent "+m.Name.ValueString(), err)
		return
	}
	a, err := r.get(ctx, created.AgentID)
	if err == nil && setPause && pause != a.Paused {
		if err = r.c.Do(ctx, "PATCH", "/v1/agents/"+created.AgentID, nil, map[string]any{"paused": pause, "if_version": a.Version}, nil); err == nil {
			a, err = r.get(ctx, created.AgentID)
		}
	}
	if err != nil {
		apiErr(&resp.Diagnostics, "read agent "+m.Name.ValueString(), err)
		return
	}
	m.fill(ctx, a)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *agentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m agentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := r.get(ctx, m.ID.ValueString())
	if err != nil {
		if NotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		apiErr(&resp.Diagnostics, "read agent "+m.Name.ValueString(), err)
		return
	}
	m.fill(ctx, a)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *agentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state agentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.ownOrg(ctx, &plan, &state); err != nil { // a saved plan: checked again before anything is written
		apiErr(&resp.Diagnostics, "change agent "+state.Name.ValueString(), err)
		return
	}
	b := plan.body(ctx, &state)
	_, grants := b["read"]
	w, web := b["web"].(map[string]any)
	if grants || web {
		cur, err := r.get(ctx, state.ID.ValueString())
		if err != nil {
			apiErr(&resp.Diagnostics, "read agent "+state.Name.ValueString(), err)
			return
		}
		// the catalogs an agent reads are grants, outside the version if_version guards: a plan that changes them is
		// applied only over the grants it read, so a change made meanwhile is not overwritten (plan again)
		if grants && !setOf(ctx, cur.Read).Equal(state.Read) {
			resp.Diagnostics.AddError("LakehouseBox: change agent "+state.Name.ValueString(), fmt.Sprintf(
				"the catalogs it reads changed since the plan (now %v): nothing was changed. Plan again.", cur.Read))
			return
		}
		if web && cur.Web != nil {
			keep := map[string]bool{}
			for _, h := range w["allow_hosts"].([]string) {
				keep[h] = true
			}
			creds := []map[string]string{}
			for _, c := range cur.Web.Credentials {
				if keep[c.Host] {
					creds = append(creds, map[string]string{"host": c.Host, "integration_id": c.IntegrationID})
				}
			}
			if len(creds) > 0 {
				w["credentials"] = creds
			}
		}
	}
	if len(b) > 0 {
		b["if_version"] = state.Version.ValueString()
		if err := r.c.Do(ctx, "PATCH", "/v1/agents/"+state.ID.ValueString(), nil, b, nil); err != nil {
			apiErr(&resp.Diagnostics, "change agent "+state.Name.ValueString(), err)
			return
		}
	}
	a, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		apiErr(&resp.Diagnostics, "read agent "+state.Name.ValueString(), err)
		return
	}
	plan.ID = state.ID
	plan.fill(ctx, a)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *agentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m agentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if err := r.c.Do(ctx, "DELETE", "/v1/agents/"+m.ID.ValueString(), nil, nil, nil); err != nil && !NotFound(err) {
		apiErr(&resp.Diagnostics, "delete agent "+m.Name.ValueString(), err)
	}
}

// `tofu import lakehousebox_agent.x <name or id>`; Read fills the rest.
func (r *agentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	a, err := r.get(ctx, req.ID)
	if err != nil {
		apiErr(&resp.Diagnostics, "import agent "+req.ID, err)
		return
	}
	var m agentModel
	m.Prompt = types.StringNull()
	m.fill(ctx, a)
	m.Org = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
