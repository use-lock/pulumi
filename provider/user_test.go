package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/blang/semver"
	"github.com/pulumi/pulumi-go-provider/integration"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

func TestUserLifecycle(t *testing.T) {
	user := map[string]any{"id": userUUID, "realm": "staging", "mfa": false, "properties": map[string]any{}, "roles": []any{}, "email_verified_at": nil}
	var posted map[string]any
	var synced []any
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "/api/v1/realms/staging/users"
		switch {
		case r.Method == "POST" && r.URL.Path == base:
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Error(err)
			}
			user["email"], user["name"] = posted["email"], posted["name"]
			w.WriteHeader(201)
		case r.Method == "PUT" && r.URL.Path == base+"/"+userUUID+"/roles":
			var body map[string][]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			synced = body["roles"]
			roles := []any{}
			for _, id := range synced {
				roles = append(roles, map[string]any{"id": id, "name": "admin"})
			}
			user["roles"] = roles
			w.WriteHeader(204)
			return
		case r.Method == "PATCH" && r.URL.Path == base+"/"+userUUID:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			user["email"], user["name"] = body["email"], body["name"]
		case r.Method == "GET" && r.URL.Path == base+"/"+userUUID:
		case r.Method == "DELETE" && r.URL.Path == base+"/"+userUUID:
			w.WriteHeader(204)
			return
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": user}); err != nil {
			t.Error(err)
		}
	})
	inputs := checked(t, server, "User", property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "email": property.New("admin@example.com"), "name": property.New("Admin"),
		"roles": stringList(roleUUID, roleUUID),
	}))
	if got := inputs.Get("roles"); !got.Equals(stringList(roleUUID)) {
		t.Fatalf("roles must be unique: %v", got)
	}
	created, err := server.Create(p.CreateRequest{Urn: urn("User"), Properties: inputs})
	if err != nil || created.ID != "staging/"+userUUID || created.Properties.Get("userId").AsString() != userUUID {
		t.Fatalf("create: %+v %v", created, err)
	}
	if _, ok := posted["password"]; ok {
		t.Fatalf("no password may be sent, Lock invites the user: %v", posted)
	}
	if len(synced) != 1 || synced[0] != roleUUID {
		t.Fatalf("roles must be synced: %v", synced)
	}
	if created.Properties.Get("verified").AsBool() {
		t.Fatal("a fresh invitation is not verified")
	}
	read, err := server.Read(p.ReadRequest{Urn: urn("User"), ID: created.ID})
	if err != nil || !read.Inputs.Equals(inputs) {
		t.Fatalf("import: %+v %v", read.Inputs, err)
	}
	diff, err := server.Diff(p.DiffRequest{Urn: urn("User"), ID: read.ID, State: read.Properties, Inputs: inputs, OldInputs: inputs})
	if err != nil || diff.HasChanges {
		t.Fatalf("no drift expected: %+v %v", diff, err)
	}
	replace, err := server.Diff(p.DiffRequest{Urn: urn("User"), ID: read.ID, State: read.Properties, Inputs: inputs.Set("realm", property.New("other")), OldInputs: inputs})
	if err != nil || replace.DetailedDiff["realm"].Kind != p.UpdateReplace {
		t.Fatalf("realm must replace: %+v %v", replace, err)
	}
	changed := inputs.Set("name", property.New("Platform Admin")).Delete("roles")
	updated, err := server.Update(p.UpdateRequest{Urn: urn("User"), ID: created.ID, State: read.Properties, Inputs: changed})
	if err != nil || updated.Properties.Get("name").AsString() != "Platform Admin" || !updated.Properties.Get("roles").Equals(stringList()) {
		t.Fatalf("update: %+v %v", updated.Properties, err)
	}
	if synced == nil || len(synced) != 0 {
		t.Fatalf("omitted roles must clear them with an empty list: %v", synced)
	}
	if err := server.Delete(p.DeleteRequest{Urn: urn("User"), ID: created.ID, Properties: updated.Properties}); err != nil {
		t.Fatal(err)
	}
}

func TestUserCheckRejectsRoleNames(t *testing.T) {
	server := testProvider(t, func(w http.ResponseWriter, r *http.Request) { t.Error("check must not call the API") })
	response, err := server.Check(p.CheckRequest{Urn: urn("User"), Inputs: property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "email": property.New("a@example.com"), "name": property.New("A"), "roles": stringList("admin"),
	})})
	if err != nil || len(response.Failures) == 0 {
		t.Fatalf("expected a check failure for a role name: %+v %v", response.Failures, err)
	}
}

// Lock guards PUT .../users/{user}/roles with roles:write, not users:write.
func TestUserRolesUseTheRolesScopedToken(t *testing.T) {
	user := map[string]any{"id": userUUID, "realm": "staging", "email": "a@example.com", "name": "A", "mfa": false, "properties": map[string]any{}, "roles": []any{}, "email_verified_at": nil}
	synced := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if _, err := fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":300}`, r.PostForm.Get("scope")); err != nil {
				t.Error(err)
			}
			return
		}
		want := "Bearer users:read users:write"
		if r.Method == "PUT" && r.URL.Path == "/api/v1/realms/staging/users/"+userUUID+"/roles" {
			want = "Bearer roles:read roles:write"
			synced = true
		}
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("%s %s: got token %q, want %q", r.Method, r.URL.Path, got, want)
			w.WriteHeader(403)
			return
		}
		switch r.Method {
		case "POST":
			w.WriteHeader(201)
		case "PUT":
			w.WriteHeader(204)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": user}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(api.Close)
	provider, err := New()
	if err != nil {
		t.Fatal(err)
	}
	server, err := integration.NewServer(t.Context(), "lock", semver.MustParse("0.1.0"), integration.WithProvider(provider))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Configure(p.ConfigureRequest{Args: property.NewMap(map[string]property.Value{
		"baseUrl": property.New(api.URL), "clientId": property.New("id"), "clientSecret": property.New("secret"),
	})}); err != nil {
		t.Fatal(err)
	}
	inputs := checked(t, server, "User", property.NewMap(map[string]property.Value{
		"realm": property.New("staging"), "email": property.New("a@example.com"), "name": property.New("A"), "roles": stringList(roleUUID),
	}))
	if _, err := server.Create(p.CreateRequest{Urn: urn("User"), Properties: inputs}); err != nil {
		t.Fatal(err)
	}
	if !synced {
		t.Fatal("roles were not synced")
	}
}
