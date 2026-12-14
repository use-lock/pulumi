package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

const (
	tenantUUID   = "0c1f2a8e-5b7d-4c6e-9f10-2a3b4c5d6e7f"
	roleUUID     = "7d9e1f20-3a4b-4c5d-8e6f-708192a3b4c5"
	presetUUID   = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	userUUID     = "9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a"
	resourceUUID = "1b43027c-7ef1-435f-b029-74409311bcca"
)

func stringList(values ...string) property.Value {
	items := make([]property.Value, len(values))
	for i, value := range values {
		items[i] = property.New(value)
	}
	return property.New(property.NewArray(items))
}

func checked(t *testing.T, server interface {
	Check(p.CheckRequest) (p.CheckResponse, error)
}, kind string, inputs property.Map) property.Map {
	t.Helper()
	response, err := server.Check(p.CheckRequest{Urn: urn(kind), Inputs: inputs})
	if err != nil || len(response.Failures) > 0 {
		t.Fatalf("check %s: %+v %v", kind, response.Failures, err)
	}
	return response.Inputs
}

func TestRoleLifecycle(t *testing.T) {
	role := map[string]any{}
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := "/api/v1/realms/staging/roles"
		if r.Method != "POST" {
			path += "/" + roleUUID
		}
		if r.URL.Path != path {
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
		}
		switch r.Method {
		case "DELETE":
			w.WriteHeader(204)
			return
		case "POST", "PATCH":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if _, ok := body["scopes"].([]any); !ok {
				t.Errorf("scopes must always be sent: %v", body)
			}
			if _, ok := body["resources"].([]any); !ok {
				t.Errorf("resources must always be sent: %v", body)
			}
			if r.Method == "PATCH" {
				if _, ok := body["kind"]; ok {
					t.Errorf("kind cannot be changed: %v", body)
				}
				if description, ok := body["description"]; !ok || description != nil {
					t.Errorf("a removed description must be cleared: %v", body)
				}
			}
			for key, value := range body {
				role[key] = value
			}
			if r.Method == "POST" {
				w.WriteHeader(201)
			}
		}
		data := map[string]any{"id": roleUUID, "realm": "staging", "protected": false, "tenant": nil}
		for key, value := range role {
			data[key] = value
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	})
	inputs := checked(t, server, "Role", property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "name": property.New("editor"), "description": property.New("Edits"),
		"kind": property.New("tenant_preset"), "scopes": stringList("docs:write", "docs:read", "docs:read"),
		"resources": stringList(resourceUUID),
	}))
	if got := inputs.Get("scopes"); !got.Equals(stringList("docs:read", "docs:write")) {
		t.Fatalf("scopes must be sorted and unique: %v", got)
	}
	created, err := server.Create(p.CreateRequest{Urn: urn("Role"), Properties: inputs})
	if err != nil || created.ID != "staging/"+roleUUID || created.Properties.Get("roleId").AsString() != roleUUID {
		t.Fatalf("create: %+v %v", created, err)
	}
	if role["kind"] != "tenant_preset" || role["description"] != "Edits" {
		t.Fatalf("unexpected create body: %v", role)
	}
	read, err := server.Read(p.ReadRequest{Urn: urn("Role"), ID: created.ID})
	if err != nil || !read.Inputs.Equals(inputs) {
		t.Fatalf("import: %+v %v", read.Inputs, err)
	}
	diff, err := server.Diff(p.DiffRequest{Urn: urn("Role"), ID: read.ID, State: read.Properties, Inputs: inputs, OldInputs: inputs})
	if err != nil || diff.HasChanges {
		t.Fatalf("no drift expected: %+v %v", diff, err)
	}
	replace, err := server.Diff(p.DiffRequest{Urn: urn("Role"), ID: read.ID, State: read.Properties, Inputs: inputs.Set("kind", property.New("realm")), OldInputs: inputs})
	if err != nil || replace.DetailedDiff["kind"].Kind != p.UpdateReplace {
		t.Fatalf("kind must replace: %+v %v", replace, err)
	}
	changed := inputs.Delete("description").Set("scopes", stringList())
	updated, err := server.Update(p.UpdateRequest{Urn: urn("Role"), ID: created.ID, State: read.Properties, Inputs: changed})
	if err != nil || !updated.Properties.Get("scopes").Equals(stringList()) || !updated.Properties.Get("description").IsNull() {
		t.Fatalf("update: %+v %v", updated.Properties, err)
	}
	if err := server.Delete(p.DeleteRequest{Urn: urn("Role"), ID: created.ID, Properties: updated.Properties}); err != nil {
		t.Fatal(err)
	}
}

func TestRoleCheckRequiresTenantOnlyForTenantRoles(t *testing.T) {
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) { t.Error("check must not call the API") })
	base := map[string]property.Value{"realm": property.New("staging"), "name": property.New("r")}
	cases := map[string]map[string]property.Value{
		"tenant role without tenant": {"kind": property.New("tenant")},
		"realm role with tenant":     {"tenant": property.New(tenantUUID)},
		"tenant not a UUID":          {"kind": property.New("tenant"), "tenant": property.New("acme")},
		"resource not a UUID":        {"resources": stringList("api")},
	}
	for name, extra := range cases {
		values := map[string]property.Value{}
		for key, value := range base {
			values[key] = value
		}
		for key, value := range extra {
			values[key] = value
		}
		response, err := server.Check(p.CheckRequest{Urn: urn("Role"), Inputs: property.NewMap(values)})
		if err != nil || len(response.Failures) == 0 {
			t.Errorf("%s: expected a check failure, got %+v %v", name, response.Failures, err)
		}
	}
	defaults := checked(t, server, "Role", property.NewMap(base))
	if defaults.Get("kind").AsString() != "realm" {
		t.Fatalf("kind must default to realm: %v", defaults)
	}
}

func TestTenantLifecycle(t *testing.T) {
	tenant := map[string]any{"id": tenantUUID, "realm": "staging", "personal": false, "members": 1}
	var posted map[string]any
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := "/api/v1/realms/staging/tenants"
		if r.Method != "POST" {
			path += "/" + tenantUUID
		}
		if r.URL.Path != path {
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
		}
		switch r.Method {
		case "DELETE":
			w.WriteHeader(204)
			return
		case "POST", "PATCH":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if r.Method == "POST" {
				posted = body
				w.WriteHeader(201)
			} else if _, ok := body["owner"]; ok {
				t.Errorf("owner is only sent at creation: %v", body)
			}
			tenant["name"], tenant["slug"] = body["name"], body["slug"]
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": tenant}); err != nil {
			t.Error(err)
		}
	})
	inputs := checked(t, server, "Tenant", property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "name": property.New("Acme"), "slug": property.New("acme"), "owner": property.New(userUUID),
	}))
	created, err := server.Create(p.CreateRequest{Urn: urn("Tenant"), Properties: inputs})
	if err != nil || created.ID != "staging/"+tenantUUID || created.Properties.Get("tenantId").AsString() != tenantUUID {
		t.Fatalf("create: %+v %v", created, err)
	}
	if posted["owner"] != userUUID || posted["slug"] != "acme" {
		t.Fatalf("unexpected create body: %v", posted)
	}
	read, err := server.Read(p.ReadRequest{Urn: urn("Tenant"), ID: created.ID, Inputs: inputs, Properties: created.Properties})
	if err != nil || !read.Inputs.Equals(inputs) {
		t.Fatalf("refresh must keep the owner input: %+v %v", read.Inputs, err)
	}
	imported, err := server.Read(p.ReadRequest{Urn: urn("Tenant"), ID: created.ID})
	if err != nil || !imported.Inputs.Get("owner").IsNull() || imported.Inputs.Get("slug").AsString() != "acme" {
		t.Fatalf("import: %+v %v", imported.Inputs, err)
	}
	updated, err := server.Update(p.UpdateRequest{Urn: urn("Tenant"), ID: created.ID, State: read.Properties, Inputs: inputs.Set("slug", property.New("acme-inc"))})
	if err != nil || updated.Properties.Get("slug").AsString() != "acme-inc" {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if err := server.Delete(p.DeleteRequest{Urn: urn("Tenant"), ID: created.ID, Properties: updated.Properties}); err != nil {
		t.Fatal(err)
	}
}

func TestTenantMemberLifecycle(t *testing.T) {
	var member map[string]any
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/realms/staging/tenants/"+tenantUUID+"/members/"+userUUID {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.Method {
		case "DELETE":
			member = nil
			w.WriteHeader(204)
			return
		case "PUT":
			var body struct {
				Roles []string `json:"roles"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Roles == nil {
				t.Errorf("roles must always be sent: %v", err)
			}
			roles := []any{}
			for _, id := range body.Roles {
				roles = append(roles, map[string]any{"id": id, "name": "role-" + id[:4]})
			}
			member = map[string]any{"user": userUUID, "email": "ada@example.com", "name": "Ada", "roles": roles, "created_at": "2026-12-13T00:00:00Z"}
		case "GET":
			if member == nil {
				w.WriteHeader(404)
				return
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": member}); err != nil {
			t.Error(err)
		}
	})
	inputs := checked(t, server, "TenantMember", property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "tenant": property.New(tenantUUID), "user": property.New(userUUID),
		"roles": stringList(roleUUID, presetUUID),
	}))
	created, err := server.Create(p.CreateRequest{Urn: urn("TenantMember"), Properties: inputs})
	if err != nil || created.ID != "staging/"+tenantUUID+"/"+userUUID || created.Properties.Get("email").AsString() != "ada@example.com" {
		t.Fatalf("create: %+v %v", created, err)
	}
	read, err := server.Read(p.ReadRequest{Urn: urn("TenantMember"), ID: created.ID})
	if err != nil || !read.Inputs.Equals(inputs) {
		t.Fatalf("import: %+v %v", read.Inputs, err)
	}
	diff, err := server.Diff(p.DiffRequest{Urn: urn("TenantMember"), ID: read.ID, State: read.Properties, Inputs: inputs, OldInputs: inputs})
	if err != nil || diff.HasChanges {
		t.Fatalf("role order must not drift: %+v %v", diff, err)
	}
	cleared := checked(t, server, "TenantMember", inputs.Delete("roles"))
	updated, err := server.Update(p.UpdateRequest{Urn: urn("TenantMember"), ID: created.ID, State: read.Properties, Inputs: cleared})
	if err != nil || !updated.Properties.Get("roles").Equals(stringList()) {
		t.Fatalf("clearing roles: %+v %v", updated.Properties, err)
	}
	if err := server.Delete(p.DeleteRequest{Urn: urn("TenantMember"), ID: created.ID, Properties: updated.Properties}); err != nil {
		t.Fatal(err)
	}
	gone, err := server.Read(p.ReadRequest{Urn: urn("TenantMember"), ID: created.ID})
	if err != nil || gone.ID != "" {
		t.Fatalf("a removed member must disappear: %+v %v", gone, err)
	}
}

func TestTenancyResourcesRejectMalformedImportIDs(t *testing.T) {
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("malformed IDs must not send requests: %s", r.URL.Path)
	})
	cases := map[string][]string{
		"Role":         {"staging", "staging/", "/" + roleUUID, "staging/a/b", "staging/.."},
		"Tenant":       {"staging", "staging/a/b", "../" + tenantUUID},
		"TenantMember": {"staging/" + tenantUUID, "staging/" + tenantUUID + "/", "staging/a/b/c"},
	}
	for kind, ids := range cases {
		for _, id := range ids {
			if _, err := server.Read(p.ReadRequest{Urn: urn(kind), ID: id}); err == nil {
				t.Errorf("%s accepted malformed ID %q", kind, id)
			}
		}
	}
}

func TestTenancyResourcesSanitizeErrors(t *testing.T) {
	for _, status := range []int{401, 403, 422, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if _, err := fmt.Fprint(w, `{"message":"secret-must-not-leak"}`); err != nil {
					t.Error(err)
				}
			})
			for kind, id := range map[string]string{"Role": "staging/" + roleUUID, "Tenant": "staging/" + tenantUUID, "TenantMember": "staging/" + tenantUUID + "/" + userUUID} {
				_, err := server.Read(p.ReadRequest{Urn: urn(kind), ID: id})
				if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) || strings.Contains(err.Error(), "secret-must-not-leak") {
					t.Errorf("%s: expected sanitized HTTP %d error, got %v", kind, status, err)
				}
			}
		})
	}
}

func TestRolesAndTenantsUseTheirOwnScopedTokens(t *testing.T) {
	scopes := map[string]bool{}
	var baseURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			scope := r.PostForm.Get("scope")
			scopes[scope] = true
			if _, err := fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":300}`, scope); err != nil {
				t.Error(err)
			}
			return
		}
		want := "Bearer roles:read roles:write"
		if strings.Contains(r.URL.Path, "/tenants/") {
			want = "Bearer tenants:read tenants:write"
		}
		if r.Header.Get("Authorization") != want {
			t.Errorf("wrong token for %s: %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	baseURL = server.URL
	config := Config{BaseURL: baseURL, ClientID: "id", ClientSecret: "secret"}
	if err := config.Configure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := config.roles.GetRole(t.Context(), "staging", roleUUID); !isNotFound(err) {
		t.Fatal(err)
	}
	if _, err := config.tenants.GetTenant(t.Context(), "staging", tenantUUID); !isNotFound(err) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(scopes, map[string]bool{"roles:read roles:write": true, "tenants:read tenants:write": true}) {
		t.Fatalf("unexpected token scopes: %v", scopes)
	}
}

func TestRealmSettingsSendTenancy(t *testing.T) {
	enabled, personal := true, false
	encoded, err := json.Marshal(settingsToWire(&RealmSettings{Tenancy: &enabled, TenantOnRegistration: &personal}))
	if err != nil || string(encoded) != `{"tenancy":true,"tenant_on_registration":false}` {
		t.Fatalf("unexpected settings body: %s %v", encoded, err)
	}
	settings, err := settingsFromResponse([]byte(`{"data":{"settings":{"tenancy":true,"tenant_on_registration":false,"password_min_length":12}}}`), &RealmSettings{Tenancy: &personal, TenantOnRegistration: &enabled})
	if err != nil || settings.Tenancy == nil || !*settings.Tenancy || settings.TenantOnRegistration == nil || *settings.TenantOnRegistration || settings.PasswordMinLength != nil {
		t.Fatalf("unexpected settings: %+v %v", settings, err)
	}
}
