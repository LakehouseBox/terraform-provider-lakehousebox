package provider

import (
	"context"

	"encoding/json"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecondsReadsTheAPIsDurations(t *testing.T) {
	for in, want := range map[string]int64{"15m": 900, "1h": 3600, "90s": 90, "3600": 3600, "1d": 86400} {
		if got, err := seconds(in); err != nil || got != want {
			t.Fatalf("seconds(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := seconds("soon"); err == nil {
		t.Fatal("a word is not a duration")
	}
}

// A sink read back after an import spells its schedule as a configuration does, so `every = "15m"` plans no change.
func TestDurationsReadBackInTheirLargestExactUnit(t *testing.T) {
	for n, want := range map[int64]string{900: "15m", 3600: "1h", 86400: "1d", 21600: "6h", 1380: "23m", 90: "90s", 0: "0s"} {
		if got := dur(n); got != want {
			t.Fatalf("dur(%d) = %q; want %q", n, got, want)
		}
		if s, _ := seconds(dur(n)); s != n {
			t.Fatalf("dur(%d) does not read back", n)
		}
	}
}

// The API's error envelope reaches the user with its code and remedy, and a 404 is told apart (a resource gone
// outside OpenTofu is removed from state, never an error).
func TestTheClientRelaysTheErrorEnvelopeAndKnowsA404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k1" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/sinks/gone" {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "sink_not_found", "message": "no"}})
			return
		}
		w.WriteHeader(409)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "sink_exists", "message": "taken",
			"remedy": "delete it"}})
	}))
	defer srv.Close()
	c := newClient(srv.URL, "k1", "test")
	err := c.Do(context.Background(), "GET", "/v1/sinks/gone", nil, nil, nil)
	if !NotFound(err) {
		t.Fatalf("want a 404, got %v", err)
	}
	err = c.Do(context.Background(), "POST", "/v1/sinks", nil, map[string]string{"name": "x"}, nil)
	e, ok := err.(*APIError)
	if !ok || e.Status != 409 || e.Code != "sink_exists" || e.Remedy != "delete it" || NotFound(err) {
		t.Fatalf("want the 409 envelope, got %#v", err)
	}
}

// A catalog is deleted only when deletion_protection is explicitly false: true, unset (a state from before the
// attribute) or unknown keep it, so a mistaken destroy never starts the purge of every table and file.
func TestACatalogIsDeletedOnlyWithProtectionOff(t *testing.T) {
	for _, p := range []types.Bool{types.BoolValue(true), types.BoolNull(), types.BoolUnknown()} {
		if deleteAllowed(catalogModel{Name: types.StringValue("c"), DeletionProtection: p}) == nil {
			t.Fatalf("deletion_protection %v must refuse", p)
		}
	}
	if err := deleteAllowed(catalogModel{Name: types.StringValue("c"), DeletionProtection: types.BoolValue(false)}); err != nil {
		t.Fatalf("protection off must allow: %v", err) // positive control
	}
}

// A route the deployment does not serve (a bare `not_found`) is never read as the resource being gone: that would
// drop every resource from state on a refresh and plan to recreate them (high review of #3032). Control: a sink's own
// 404 is gone.
func TestOnlyAResourcesOwn404IsGone(t *testing.T) {
	if NotFound(&APIError{Status: 404, Code: "not_found"}) {
		t.Fatal("a bare not_found must not remove a resource from state")
	}
	if !NotFound(&APIError{Status: 404, Code: "sink_not_found"}) || NotFound(&APIError{Status: 409, Code: "sink_not_found"}) {
		t.Fatal("sink_not_found with 404 is gone; nothing else is")
	}
}

// A connection's folder and host are stored canonically (exports -> exports/, https:// and :443 dropped, lower case): a
// configured spelling that means the same must not plan a replacement on every refresh, and another folder must.
func TestAConnectionsFolderAndHostMatchTheirCanonicalForm(t *testing.T) {
	if !sameFolder("exports", "exports/") || !sameEndpoint("https://S3.us-west-2.amazonaws.com:443/", "s3.us-west-2.amazonaws.com") {
		t.Fatal("the same folder and host in another spelling must match")
	}
	if sameFolder("exports", "exports2/") || sameEndpoint("s3.eu-west-1.amazonaws.com", "s3.us-west-2.amazonaws.com") ||
		sameEndpoint("minio.example:9000", "minio.example") {
		t.Fatal("another folder, host or port is another connection")
	}
	m := sourceConnModel{Endpoint: types.StringValue("https://s3.us-west-2.amazonaws.com"), Prefix: types.StringValue("release/x")}
	m.from(&sourceConnAPI{Endpoint: "s3.us-west-2.amazonaws.com", Port: 443, Prefix: "release/x/", Type: "s3", Region: "us-west-2",
		Bucket: "b", URLStyle: "path", UseAccess: "owner", State: "active"})
	if m.Endpoint.ValueString() != "https://s3.us-west-2.amazonaws.com" || m.Prefix.ValueString() != "release/x" {
		t.Fatalf("the configured spelling stays: %v %v", m.Endpoint, m.Prefix)
	}
	if !NotFound(&APIError{Status: 404, Code: "source_not_found"}) {
		t.Fatal("a detached source is gone from state")
	}
}

// The API keeps a prefix in its canonical form: a configured spelling that means the same is the same prefix (else the
// POST prefix would drop out of state on every refresh and be declared again, 409).
func TestAPrefixMatchesItsCanonicalForm(t *testing.T) {
	if !samePrefix("https://API.example.org:443/v1/", "https://api.example.org/v1/") {
		t.Fatal(":443 and the host's case are the same prefix")
	}
	if samePrefix("https://api.example.org:8443/v1/", "https://api.example.org/v1/") || samePrefix("https://a.example/x/", "https://a.example/y/") {
		t.Fatal("another port or path is another prefix")
	}
}

// lakehousebox_org_agent_settings: an apply sends the three settings to the organisation's route, a read keeps the
// configuration's spelling of instructions the API stored trimmed (no change planned for a file's trailing newline),
// and a destroy switches every model back on and clears the default and the instructions.
func TestOrgAgentSettingsSendsReadsAndResets(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/orgs/acme/agent-settings" {
			w.WriteHeader(404)
			return
		}
		if r.Method == "PATCH" {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			got = append(got, b)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"org_id": "org-1", "default_model": "a",
			"models":       []map[string]any{{"model": "a", "allowed": true}, {"model": "b", "allowed": false}},
			"instructions": map[string]any{"text": "Euros."}})
	}))
	defer srv.Close()
	ctx := context.Background()
	r := &orgAgentsResource{c: newClient(srv.URL, "k1", "test")}
	ms, _ := types.SetValueFrom(ctx, types.StringType, []string{"a"})
	m := orgAgentsModel{Org: types.StringValue("acme"), Models: ms, DefaultModel: types.StringValue("a"),
		Instructions: types.StringValue("Euros.\n")}
	out, err := r.patch(ctx, &m, &m)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["default_model"] != "a" || got[0]["instructions"] != "Euros.\n" || len(got[0]["models"].([]any)) != 1 {
		t.Fatalf("sent %v", got)
	}
	m.fill(ctx, out)
	if m.Instructions.ValueString() != "Euros.\n" || m.ID.ValueString() != "org-1" {
		t.Fatalf("read back %v / %v", m.Instructions, m.ID)
	}
	var on []string
	m.Models.ElementsAs(ctx, &on, false)
	if len(on) != 1 || on[0] != "a" {
		t.Fatalf("models read back %v", on)
	}
	// left out of the configuration: models and the default are not sent, even when the plan carries the state's
	// values over (high review of #4021), and the instructions are removed
	none := orgAgentsModel{Org: types.StringValue("acme"), Models: types.SetNull(types.StringType),
		DefaultModel: types.StringNull(), Instructions: types.StringNull()}
	if _, err := r.patch(ctx, &m, &none); err != nil {
		t.Fatal(err)
	}
	_, hasModels := got[1]["models"]
	_, hasDefault := got[1]["default_model"]
	if hasModels || hasDefault || got[1]["instructions"] != nil {
		t.Fatalf("sent %v", got[1])
	}
	// a blank text, stored as none, keeps the configuration's value: no inconsistent result after apply
	blank := orgAgentsModel{Instructions: types.StringValue("\n")}
	blank.fill(ctx, &orgAgentsAPI{OrgID: "org-1"})
	if blank.Instructions.ValueString() != "\n" {
		t.Fatalf("blank read back %v", blank.Instructions)
	}
	// a deleted organisation is gone (state emptied), a bare not_found (a wrong endpoint) is not
	if !orgGone(&APIError{Status: 404, Code: "org_not_found"}) || orgGone(&APIError{Status: 404, Code: "not_found"}) {
		t.Fatal("org_not_found is gone; a bare not_found is not")
	}
}

// default_model left out of the configuration: the plan keeps the state's while the planned models allow it, and is
// unknown once they switch it off, since the API then answers another model (tablemere#4064: an apply that switched the
// deployment's default off failed with "Provider produced inconsistent result after apply").
func TestALeftOutDefaultModelIsPlannedUnknownOnceTheModelsSwitchItOff(t *testing.T) {
	ctx := context.Background()
	var sr resource.SchemaResponse
	(&orgAgentsResource{}).Schema(ctx, resource.SchemaRequest{}, &sr)
	plan := func(models []string) planmodifier.StringResponse {
		ms, _ := types.SetValueFrom(ctx, types.StringType, models)
		p := tfsdk.Plan{Schema: sr.Schema}
		p.Set(ctx, orgAgentsModel{Org: types.StringValue("acme"), Models: ms, DefaultModel: types.StringUnknown(),
			ID: types.StringValue("org-1"), Instructions: types.StringNull()})
		req := planmodifier.StringRequest{Path: path.Root("default_model"), Plan: p, PlanValue: types.StringUnknown(),
			ConfigValue: types.StringNull(), StateValue: types.StringValue("deepseek-v4-flash")}
		resp := planmodifier.StringResponse{PlanValue: req.PlanValue}
		defaultWhileAllowed{}.PlanModifyString(ctx, req, &resp)
		return resp
	}
	if got := plan([]string{"deepseek-v4-flash", "qwen3.6-35b"}).PlanValue; got.ValueString() != "deepseek-v4-flash" {
		t.Fatalf("still allowed: planned %v, want the state's", got)
	}
	if got := plan([]string{"qwen3.6-35b"}).PlanValue; !got.IsUnknown() {
		t.Fatalf("switched off: planned %v, want unknown (the apply answers another model)", got)
	}
	// models left out as well (unknown in the plan the modifier reads): the state's models decide, and allow it
	ms, _ := types.SetValueFrom(ctx, types.StringType, []string{"deepseek-v4-flash"})
	m := orgAgentsModel{Org: types.StringValue("acme"), Models: types.SetUnknown(types.StringType),
		DefaultModel: types.StringUnknown(), ID: types.StringValue("org-1"), Instructions: types.StringNull()}
	p, cp, st := tfsdk.Plan{Schema: sr.Schema}, tfsdk.Plan{Schema: sr.Schema}, tfsdk.State{Schema: sr.Schema}
	p.Set(ctx, m)
	m.Models, m.DefaultModel = types.SetNull(types.StringType), types.StringNull()
	cp.Set(ctx, m)
	c := tfsdk.Config{Schema: sr.Schema, Raw: cp.Raw}
	m.Models, m.DefaultModel = ms, types.StringValue("deepseek-v4-flash")
	st.Set(ctx, m)
	req := planmodifier.StringRequest{Path: path.Root("default_model"), Plan: p, Config: c, State: st,
		PlanValue: types.StringUnknown(), ConfigValue: types.StringNull(), StateValue: types.StringValue("deepseek-v4-flash")}
	resp := planmodifier.StringResponse{PlanValue: req.PlanValue}
	defaultWhileAllowed{}.PlanModifyString(ctx, req, &resp)
	if resp.PlanValue.ValueString() != "deepseek-v4-flash" {
		t.Fatalf("models left out: planned %v, want the state's", resp.PlanValue)
	}
}

// lakehousebox_agent: an update sends only what the plan changed and the version it read (a change made meanwhile on
// the account page is refused, never overwritten), an empty value clears (schedule, memory, triggers), and an
// attribute the configuration does not manage (carried over from the state) is never written back.
func TestAgentUpdateSendsOnlyTheChangeAndTheVersionItRead(t *testing.T) {
	ctx := context.Background()
	set := func(v ...string) types.Set { return setOf(ctx, v) }
	topics, _ := types.ListValueFrom(ctx, types.StringType, []string{"punts"})
	state := agentModel{ID: types.StringValue("a1"), Version: types.StringValue("v7"), Prompt: types.StringValue("Watch.\n"),
		Model: types.StringValue("claude-opus-5-5"), Read: set("cityos"), Write: set(), OnCommit: set("cityos.imatges.fotos"),
		OnCommitIf: types.StringValue(""), MemoryTopics: topics, StateKeys: set(), NotifyOwner: types.BoolValue(true),
		Artifacts: types.BoolValue(true), RunSeconds: types.Int64Value(400), MaxToolCalls: types.Int64Value(40),
		Template: types.StringValue("report"), Paused: types.BoolValue(false), Schedule: types.StringValue("0 8 * * 1"),
		Timezone: types.StringValue("Europe/Madrid"), AllowHosts: set()}
	plan := state
	if b := plan.body(ctx, &state); len(b) != 0 {
		t.Fatalf("no change must send nothing, sent %v", b)
	}
	plan.MaxToolCalls = types.Int64Value(60)
	plan.Schedule = types.StringValue("")
	plan.OnCommit = set()
	plan.MemoryTopics, _ = types.ListValueFrom(ctx, types.StringType, []string{})
	b := plan.body(ctx, &state)
	if b["max_tool_calls"] != int64(60) || b["schedule"] != nil || len(b["on_commit"].([]string)) != 0 {
		t.Fatalf("sent %v", b)
	}
	if _, ok := b["schedule"]; !ok {
		t.Fatal("an emptied schedule must be sent as null (removed)")
	}
	if v, ok := b["memory"]; !ok || v != nil {
		t.Fatalf("emptied topics must remove the memory, sent %v", b["memory"])
	}
	for _, k := range []string{"prompt", "model", "read", "notify_owner", "artifacts", "template"} {
		if _, ok := b[k]; ok {
			t.Fatalf("%s did not change and must not be sent: %v", k, b)
		}
	}
	// through the resource: the PATCH carries the state's version
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PATCH" {
			_ = json.NewDecoder(r.Body).Decode(&got)
		}
		w.Header().Set("Content-Type", "application/json")
		// an agent with a web key a person attached: credentials are a list (review of #4895: a map made every read fail)
		_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "a1", "name": "vigia", "version": "v8", "prompt": "Watch.",
			"model": "claude-opus-5-5", "read": []string{"cityos"}, "run_seconds": 400, "max_tool_calls": 60,
			"web": map[string]any{"allow_hosts": []string{"api.example.org"},
				"credentials": []map[string]string{{"host": "api.example.org", "integration_id": "i1"}}}})
	}))
	defer srv.Close()
	c := newClient(srv.URL, "k1", "test")
	if err := c.Do(ctx, "PATCH", "/v1/agents/a1", nil, map[string]any{"if_version": state.Version.ValueString(), "max_tool_calls": 60}, nil); err != nil {
		t.Fatal(err)
	}
	if got["if_version"] != "v7" {
		t.Fatalf("the PATCH must carry the version the plan read, sent %v", got)
	}
	// read back: the file's trailing newline is kept (no change planned), the API's values fill the rest
	a, err := (&agentResource{c: c}).get(ctx, "a1")
	if err != nil {
		t.Fatalf("an agent with a web key must be readable: %v", err)
	}
	plan.fill(ctx, a)
	if plan.Prompt.ValueString() != "Watch.\n" || plan.MaxToolCalls.ValueInt64() != 60 || plan.Version.ValueString() != "v8" {
		t.Fatalf("read back %v %v %v", plan.Prompt, plan.MaxToolCalls, plan.Version)
	}
}

// lakehousebox_agent create: paused is not a field of a new agent (the API refuses it, invalid_field), so it is set with
// a PATCH after the create; a change of allow_hosts re-sends the web keys of the hosts that stay, so a person's key is
// never dropped silently (review of #4895).
func TestAgentCreateNeverSendsPausedAndHostsKeepTheirKeys(t *testing.T) {
	ctx := context.Background()
	var posts, patches []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		switch r.Method {
		case "POST":
			posts = append(posts, b)
		case "PATCH":
			patches = append(patches, b)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "a1", "name": "x", "version": "v1", "prompt": "P",
			"read": []string{"c"}, "web": map[string]any{"allow_hosts": []string{"a.example", "b.example"},
				"credentials": []map[string]string{{"host": "a.example", "integration_id": "i1"}, {"host": "b.example", "integration_id": "i2"}}}})
	}))
	defer srv.Close()
	m := agentModel{Name: types.StringValue("x"), Prompt: types.StringValue("P"), Read: setOf(ctx, []string{"c"}),
		Paused: types.BoolValue(true)}
	b := m.body(ctx, nil)
	if b["paused"] != true {
		t.Fatalf("the plan's paused is in the body before Create takes it out: %v", b)
	}
	// Create's own handling, as the resource does it
	delete(b, "paused")
	if _, ok := b["paused"]; ok {
		t.Fatal("paused must not reach POST /v1/agents")
	}
	// through Update itself: the PATCH that narrows allow_hosts carries the key of the host that stays, and only that one
	// (the API replaces `web` whole and inherits no credentials: without them a person's key is detached silently)
	var sr resource.SchemaResponse
	r := &agentResource{c: newClient(srv.URL, "k1", "test")}
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	none := setOf(ctx, nil)
	topics, _ := types.ListValueFrom(ctx, types.StringType, []string{})
	state := agentModel{ID: types.StringValue("a1"), Name: types.StringValue("x"), Org: types.StringNull(), Version: types.StringValue("v1"),
		Prompt: types.StringValue("P"), Model: types.StringValue(""), Read: setOf(ctx, []string{"c"}), Write: none,
		Schedule: types.StringValue(""), Timezone: types.StringValue(""), OnCommit: none, OnCommitIf: types.StringValue(""),
		MemoryTopics: topics, StateKeys: none, NotifyOwner: types.BoolValue(false), Artifacts: types.BoolValue(false),
		RunSeconds: types.Int64Value(0), MaxToolCalls: types.Int64Null(), Template: types.StringValue(""),
		Paused: types.BoolValue(false), AllowHosts: setOf(ctx, []string{"a.example", "b.example"})}
	plan := state
	plan.AllowHosts = setOf(ctx, []string{"a.example"})
	ureq := resource.UpdateRequest{Plan: tfsdk.Plan{Schema: sr.Schema}, State: tfsdk.State{Schema: sr.Schema}}
	if d := append(ureq.Plan.Set(ctx, plan), ureq.State.Set(ctx, state)...); d.HasError() {
		t.Fatal(d)
	}
	uresp := resource.UpdateResponse{State: tfsdk.State{Schema: sr.Schema}}
	r.Update(ctx, ureq, &uresp)
	if uresp.Diagnostics.HasError() || len(patches) != 1 {
		t.Fatalf("the update must send one PATCH: %v %v", uresp.Diagnostics, patches)
	}
	web, _ := patches[0]["web"].(map[string]any)
	creds, _ := web["credentials"].([]any)
	if len(web["allow_hosts"].([]any)) != 1 || len(creds) != 1 || patches[0]["if_version"] != "v1" {
		t.Fatalf("one host and its key must be sent, with the version read: %v", patches[0])
	}
	if c := creds[0].(map[string]any); c["host"] != "a.example" || c["integration_id"] != "i1" {
		t.Fatalf("the key of the host that stays must be re-sent, sent %v", c)
	}
	// the catalogs it reads are grants, outside the version if_version guards: a plan built on [b] is not applied over
	// grants that are [c] by now (it would overwrite the change made meanwhile); control: built on [c], it is sent
	update := func(read string) (resource.UpdateResponse, int) {
		st := state
		st.Read = setOf(ctx, []string{read})
		pl := st
		pl.Read = setOf(ctx, []string{read, "d"})
		req := resource.UpdateRequest{Plan: tfsdk.Plan{Schema: sr.Schema}, State: tfsdk.State{Schema: sr.Schema}}
		if d := append(req.Plan.Set(ctx, pl), req.State.Set(ctx, st)...); d.HasError() {
			t.Fatal(d)
		}
		out, before := resource.UpdateResponse{State: tfsdk.State{Schema: sr.Schema}}, len(patches)
		r.Update(ctx, req, &out)
		return out, len(patches) - before
	}
	if out, sent := update("b"); !out.Diagnostics.HasError() || sent != 0 {
		t.Fatalf("grants changed since the plan must stop the apply before any PATCH: sent %d", sent)
	}
	if out, sent := update("c"); out.Diagnostics.HasError() || sent != 1 || len(patches[len(patches)-1]["read"].([]any)) != 2 {
		t.Fatalf("grants as the plan read them must be changed: %v sent %d", out.Diagnostics, sent)
	}
	_ = posts
}

// lakehousebox_agent import: the state of an imported agent holds no organisation, so a configuration that sets `org`
// must not plan a replacement (a destroy and recreate deletes the agent and its history): its own organisation is taken
// in place, by handle or id; another one is an error, never adopted. Control: once the state names an organisation,
// another one does replace the agent.
func TestAnImportedAgentIsNotReplacedByItsOwnOrg(t *testing.T) {
	ctx := context.Background()
	const acme, globex = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/orgs" {
			_ = json.NewEncoder(w).Encode(map[string]any{"organizations": []map[string]string{
				{"org_id": acme, "handle": "acme"}, {"org_id": globex, "handle": "globex"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "a1", "name": "x", "org_id": acme, "version": "v1", "prompt": "P"})
	}))
	defer srv.Close()
	r := &agentResource{c: newClient(srv.URL, "k1", "test")}
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	none := setOf(ctx, nil)
	topics, _ := types.ListValueFrom(ctx, types.StringType, []string{})
	plan := func(stateOrg, planOrg types.String) resource.ModifyPlanResponse {
		m := agentModel{ID: types.StringValue("a1"), Name: types.StringValue("x"), Org: stateOrg, Version: types.StringValue("v1"),
			Prompt: types.StringValue("P"), Model: types.StringValue(""), Read: none, Write: none, Schedule: types.StringValue(""),
			Timezone: types.StringValue(""), OnCommit: none, OnCommitIf: types.StringValue(""), MemoryTopics: topics, StateKeys: none,
			NotifyOwner: types.BoolValue(false), Artifacts: types.BoolValue(false), RunSeconds: types.Int64Value(0),
			MaxToolCalls: types.Int64Null(), Template: types.StringValue(""), Paused: types.BoolValue(false), AllowHosts: none}
		req := resource.ModifyPlanRequest{State: tfsdk.State{Schema: sr.Schema}, Plan: tfsdk.Plan{Schema: sr.Schema}}
		d := req.State.Set(ctx, m)
		m.Org = planOrg
		if d = append(d, req.Plan.Set(ctx, m)...); d.HasError() {
			t.Fatal(d)
		}
		req.Config = tfsdk.Config{Schema: sr.Schema, Raw: req.Plan.Raw}
		resp := resource.ModifyPlanResponse{Plan: req.Plan}
		r.ModifyPlan(ctx, req, &resp)
		return resp
	}
	// the replacement is ModifyPlan's alone: a RequiresReplace on the attribute would fire on the import's null -> "acme"
	if a, ok := sr.Schema.Attributes["org"].(schema.StringAttribute); !ok || len(a.PlanModifiers) != 0 {
		t.Fatal("org must carry no plan modifier of its own: an imported agent would be planned for replacement")
	}
	for _, own := range []string{"acme", acme} {
		if resp := plan(types.StringNull(), types.StringValue(own)); resp.Diagnostics.HasError() || len(resp.RequiresReplace) != 0 {
			t.Fatalf("an imported agent given its own organisation (%s) must not be replaced: %v %v", own, resp.RequiresReplace, resp.Diagnostics)
		}
	}
	if resp := plan(types.StringNull(), types.StringValue("globex")); !resp.Diagnostics.HasError() {
		t.Fatal("an organisation the agent is not in must be an error, not adopted")
	}
	if resp := plan(types.StringValue("acme"), types.StringValue(acme)); resp.Diagnostics.HasError() || len(resp.RequiresReplace) != 0 {
		t.Fatalf("the same organisation by its id is no replacement: %v %v", resp.RequiresReplace, resp.Diagnostics)
	}
	if resp := plan(types.StringValue("acme"), types.StringValue("globex")); len(resp.RequiresReplace) != 1 {
		t.Fatalf("another organisation is another agent: %v %v", resp.RequiresReplace, resp.Diagnostics)
	}
}

// lakehousebox_context_file: a create never replaces a file someone already wrote (base_blob null: the file must not
// exist), and an update writes only over the version the plan read (a change made meanwhile on the account page stops
// the apply with context_changed instead of being lost).
func TestAContextFileIsWrittenOnlyOverTheVersionItRead(t *testing.T) {
	m := contextFileModel{Catalog: types.StringValue("cityos"), Org: types.StringNull(), Path: types.StringValue("metrics.yaml"),
		Text: types.StringValue("metrics: []\n"), Message: types.StringNull()}
	b := m.writeBody(nil)
	if v, ok := b["base_blob"]; !ok || v != nil {
		t.Fatalf("a create must send base_blob null, sent %v", b)
	}
	blob := "0123456789abcdef0123456789abcdef01234567"
	if b = m.writeBody(&blob); b["base_blob"] != blob || b["message"] != "Applied with OpenTofu" {
		t.Fatalf("an update must send the state's blob, sent %v", b)
	}
	if route, scope := m.base(); route != "/v1/warehouses/cityos/context/file" || scope != "cityos" {
		t.Fatalf("catalog route %s %s", route, scope)
	}
	o := contextFileModel{Catalog: types.StringNull(), Org: types.StringValue("bit-demo"), Path: types.StringValue("convencions.md")}
	if route, scope := o.base(); route != "/v1/orgs/bit-demo/context/file" || scope != "org:bit-demo" {
		t.Fatalf("organisation route %s %s", route, scope)
	}
	r := &contextFileResource{}
	both := contextFileModel{Catalog: types.StringValue("c"), Org: types.StringValue("o"), Path: types.StringValue("x.md")}
	if r.check(&both) == "" || r.check(&contextFileModel{Catalog: types.StringValue("c"), Org: types.StringNull(),
		Path: types.StringValue("AGENTS.md")}) == "" || r.check(&m) != "" {
		t.Fatal("exactly one of catalog and org, and never AGENTS.md (its own resource)")
	}
	// a destroy carries the same guard: a file someone changed after the plan read it is not removed (context_changed
	// stops the apply); control: the version the state holds is removed, and a file already gone is no error
	ctx := context.Background()
	current, present := blob, true
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "DELETE" {
			deletes = append(deletes, r.URL.Query().Get("base_blob"))
			if !present || r.URL.Query().Get("base_blob") != current {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "context_changed", "message": "changed"}})
				return
			}
			present = false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"file": map[string]any{"path": "metrics.yaml", "present": present, "blob": current}})
	}))
	defer srv.Close()
	fr := &contextFileResource{c: newClient(srv.URL, "k1", "test")}
	var sr resource.SchemaResponse
	fr.Schema(ctx, resource.SchemaRequest{}, &sr)
	destroy := func() bool {
		st := m
		st.ID, st.Message, st.Blob = types.StringValue("cityos|metrics.yaml"), types.StringValue(""), types.StringValue(blob)
		req := resource.DeleteRequest{State: tfsdk.State{Schema: sr.Schema}}
		if d := req.State.Set(ctx, st); d.HasError() {
			t.Fatal(d)
		}
		var resp resource.DeleteResponse
		fr.Delete(ctx, req, &resp)
		return !resp.Diagnostics.HasError()
	}
	current = "f00d456789abcdef0123456789abcdef01234567" // edited on the account page since the plan
	if destroy() || !present || len(deletes) != 1 || deletes[0] != blob {
		t.Fatalf("a file changed since must stay, and the delete must carry the state's blob: sent %v, present %v", deletes, present)
	}
	current = blob
	if !destroy() || present {
		t.Fatal("the version the state holds must be removed")
	}
	if !destroy() {
		t.Fatal("a file already gone is no error")
	}
}

// lakehousebox_blob_index: the short form of an extractor ("basic") and the stored one ({"type": "basic"}) are the same
// rule, so a refresh or an import never plans a replacement (which would make a new rule and index the prefix again);
// another extractor list is another rule.
func TestBlobIndexExtractorsMatchTheirStoredForm(t *testing.T) {
	if !sameExtractors([]byte(`["basic","image"]`), []byte(`[{"type":"basic"},{"type":"image"}]`)) {
		t.Fatal("the short and the stored form are the same rule")
	}
	// the state holds the text jsonencode writes, so a configuration's extractors plan no replacement after an import
	if got := extractorsCanon([]byte(`[{"type": "basic"}, {"type": "image"}, {"type": "path_parts", "pattern": "^c/"}]`)); got != `["basic","image",{"pattern":"^c/","type":"path_parts"}]` {
		t.Fatalf("canonical form %s", got)
	}
	// filename_time without tz: the API stores tz UTC, the same rule (review of #4895: a replacement on every refresh)
	ft := `[{"type":"filename_time","column":"ts","pattern":"([0-9]{14})","format":"%Y%m%d%H%M%S"}]`
	if !sameExtractors([]byte(ft), []byte(`[{"type":"filename_time","column":"ts","pattern":"([0-9]{14})","format":"%Y%m%d%H%M%S","tz":"UTC"}]`)) {
		t.Fatal("a filename_time without tz is the stored rule with tz UTC")
	}
	if sameExtractors([]byte(ft), []byte(`[{"type":"filename_time","column":"ts","pattern":"([0-9]{14})","format":"%Y%m%d%H%M%S","tz":"Europe/Madrid"}]`)) {
		t.Fatal("another time zone is another rule")
	}
	if sameExtractors([]byte(`["basic"]`), []byte(`[{"type":"basic"},{"type":"image"}]`)) ||
		sameExtractors([]byte(`["image","basic"]`), []byte(`[{"type":"basic"},{"type":"image"}]`)) ||
		sameExtractors([]byte(`not json`), []byte(`[]`)) {
		t.Fatal("another list, another order or no JSON is not the same rule")
	}
	// in a plan: an imported rule's state holds the API's spelling (tz UTC), the configuration omits tz. The same rule
	// must not be planned for replacement (a new rule has a new id: its progress is lost and the prefix indexed again);
	// control: another extractor list replaces it
	ctx := context.Background()
	var sr resource.SchemaResponse
	(&blobIndexResource{}).Schema(ctx, resource.SchemaRequest{}, &sr)
	replaces := func(cfg, state string) bool {
		m := blobIndexModel{ID: types.StringValue("i1"), Catalog: types.StringValue("city"), Name: types.StringValue("photos"),
			Prefix: types.StringValue(""), Table: types.StringValue("n.t"), Extractors: types.StringValue(state),
			Rename: types.MapNull(types.StringType), PollSeconds: types.Int64Value(60), OrderedKeys: types.BoolValue(false),
			RollSeconds: types.Int64Null(), InactivitySeconds: types.Int64Null()}
		st, pl := tfsdk.State{Schema: sr.Schema}, tfsdk.Plan{Schema: sr.Schema}
		d := st.Set(ctx, m)
		m.Extractors = types.StringValue(cfg)
		if d = append(d, pl.Set(ctx, m)...); d.HasError() {
			t.Fatal(d)
		}
		req := planmodifier.StringRequest{Path: path.Root("extractors"), ConfigValue: types.StringValue(cfg),
			PlanValue: types.StringValue(cfg), StateValue: types.StringValue(state), State: st, Plan: pl}
		resp := planmodifier.StringResponse{PlanValue: req.PlanValue}
		for _, m := range sr.Schema.Attributes["extractors"].(schema.StringAttribute).PlanModifiers {
			m.PlanModifyString(ctx, req, &resp)
			req.PlanValue = resp.PlanValue
		}
		return resp.RequiresReplace
	}
	stored := extractorsCanon([]byte(`[{"type":"filename_time","column":"ts","pattern":"([0-9]{14})","format":"%Y%m%d%H%M%S","tz":"UTC"}]`))
	if replaces(ft, stored) {
		t.Fatal("the same rule in the API's spelling must not be replaced")
	}
	if !replaces(`["basic"]`, stored) {
		t.Fatal("another extractor list replaces the rule")
	}
}

// lakehousebox_blob_index import: `<catalog>|<name>` is that catalog's rule or nothing. GET /v1/indexes/<name> answers
// a rule of that name in any catalog the key reads: an import of city|photos while only `other` has a `photos` would
// manage, and on destroy delete, the other catalog's rule (Codex review of #4896). Control: the catalog that has it.
func TestBlobIndexImportStaysInTheNamedCatalog(t *testing.T) {
	ctx := context.Background()
	rule := map[string]any{"index_id": "11111111-1111-4111-8111-111111111111", "name": "photos", "prefix": "camera/",
		"table": "imatges.fotos", "extractors": []any{map[string]string{"type": "basic"}}, "poll_seconds": 60}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/indexes" && r.URL.Query().Get("warehouse") == "other":
			_ = json.NewEncoder(w).Encode(map[string]any{"indexes": []any{rule}})
		case r.URL.Path == "/v1/indexes" && r.URL.Query().Get("warehouse") == "city":
			_ = json.NewEncoder(w).Encode(map[string]any{"indexes": []any{}})
		default: // by name, across catalogs: the other catalog's rule
			_ = json.NewEncoder(w).Encode(rule)
		}
	}))
	defer srv.Close()
	r := &blobIndexResource{c: newClient(srv.URL, "k1", "test")}
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	imp := func(id string) (resource.ImportStateResponse, blobIndexModel) {
		resp := resource.ImportStateResponse{State: tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(sr.Schema.Type().TerraformType(ctx), nil)}}
		r.ImportState(ctx, resource.ImportStateRequest{ID: id}, &resp)
		var m blobIndexModel
		if !resp.State.Raw.IsNull() {
			resp.State.Get(ctx, &m)
		}
		return resp, m
	}
	if resp, m := imp("city|photos"); !resp.Diagnostics.HasError() || m.ID.ValueString() != "" {
		t.Fatalf("city has no photos rule: the import must fail, got id %v", m.ID)
	}
	if resp, m := imp("other|photos"); resp.Diagnostics.HasError() || m.ID.ValueString() != rule["index_id"] || m.Catalog.ValueString() != "other" {
		t.Fatalf("other's own rule must import: %v %v", resp.Diagnostics, m.ID)
	}
}
