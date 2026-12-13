package provider

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/use-lock/client-go/management"
)

type Role struct{}

type RoleKind string

func (RoleKind) Values() []infer.EnumValue[RoleKind] {
	return []infer.EnumValue[RoleKind]{
		{Name: "Realm", Value: "realm", Description: "Applies across the realm."},
		{Name: "TenantPreset", Value: "tenant_preset", Description: "Offered in every tenant of a realm with tenancy."},
		{Name: "TenantOwner", Value: "tenant_owner", Description: "Offered in every tenant and given to the user who creates it."},
		{Name: "Tenant", Value: "tenant", Description: "Belongs to one tenant, named by tenant."},
	}
}

type RoleArgs struct {
	Realm       string    `pulumi:"realm" provider:"replaceOnChanges"`
	Name        string    `pulumi:"name"`
	Description *string   `pulumi:"description,optional"`
	Kind        *RoleKind `pulumi:"kind,optional" provider:"replaceOnChanges"`
	Tenant      *string   `pulumi:"tenant,optional" provider:"replaceOnChanges"`
	Scopes      []string  `pulumi:"scopes,optional"`
	Resources   []string  `pulumi:"resources,optional"`
}

type RoleState struct {
	RoleArgs
	RoleID    string `pulumi:"roleId"`
	Protected bool   `pulumi:"protected"`
}

func (r *Role) Annotate(a infer.Annotator) {
	a.SetToken("index", "Role")
	a.Describe(&r, "A role that grants scopes of the realm's protected resources. In a realm with tenancy, roles can also apply inside tenants. Import using realm-slug/role-uuid.")
}

func (r *RoleArgs) Annotate(a infer.Annotator) {
	a.Describe(&r.Realm, "Realm slug. Changing it replaces the role.")
	a.Describe(&r.Name, "Name of the role, unique within the realm, or within its tenant for a tenant role.")
	a.Describe(&r.Description, "What the role is for. Omit to clear it.")
	a.Describe(&r.Kind, "Where the role applies. The tenant kinds need a realm with tenancy. Changing it replaces the role.")
	a.Describe(&r.Tenant, "UUID of the tenant a `tenant` role belongs to, such as a Tenant's tenantId. Required for and only allowed with kind `tenant`. Changing it replaces the role.")
	a.Describe(&r.Scopes, "Scope values of the realm's protected resources the role grants. Authoritative: omitting it or using an empty list grants none.")
	a.Describe(&r.Resources, "UUIDs of protected resources (a ProtectedResource's resourceId) the role grants every scope of, including scopes declared later. Authoritative: omitting it or using an empty list grants none.")
	a.SetDefault(&r.Kind, RoleKind("realm"))
}

func (r *RoleState) Annotate(a infer.Annotator) {
	a.Describe(&r.RoleID, "UUID of the role, as used in TenantMember roles.")
	a.Describe(&r.Protected, "Whether Lock reconciles the role on deploy; such roles cannot be changed through the API.")
}

func (Role) Check(ctx context.Context, req infer.CheckRequest) (infer.CheckResponse[RoleArgs], error) {
	args, failures, err := infer.DefaultCheck[RoleArgs](ctx, req.NewInputs)
	if err != nil {
		return infer.CheckResponse[RoleArgs]{Inputs: args, Failures: failures}, err
	}
	if args.Kind == nil {
		realm := RoleKind("realm")
		args.Kind = &realm
	}
	args.Scopes = sortedSet(args.Scopes)
	args.Resources = sortedSet(args.Resources)
	if *args.Kind == "tenant" && args.Tenant == nil {
		failures = append(failures, p.CheckFailure{Property: "tenant", Reason: "a role of kind tenant needs a tenant"})
	}
	if *args.Kind != "tenant" && args.Tenant != nil {
		failures = append(failures, p.CheckFailure{Property: "tenant", Reason: "only a role of kind tenant belongs to a tenant"})
	}
	if args.Tenant != nil && !isUUID(*args.Tenant) {
		failures = append(failures, p.CheckFailure{Property: "tenant", Reason: "tenant must be a UUID"})
	}
	for _, resource := range args.Resources {
		if !isUUID(resource) {
			failures = append(failures, p.CheckFailure{Property: "resources", Reason: fmt.Sprintf("%q is not a UUID", resource)})
		}
	}
	return infer.CheckResponse[RoleArgs]{Inputs: args, Failures: failures}, nil
}

func (Role) Create(ctx context.Context, req infer.CreateRequest[RoleArgs]) (infer.CreateResponse[RoleState], error) {
	if req.DryRun {
		return infer.CreateResponse[RoleState]{Output: RoleState{RoleArgs: req.Inputs}}, nil
	}
	args := req.Inputs
	kind := management.RoleKind("realm")
	if args.Kind != nil {
		kind = management.RoleKind(*args.Kind)
	}
	scopes, resources := nonNil(args.Scopes), nonNil(args.Resources)
	body := management.CreateRoleData{Name: args.Name, Kind: &kind, Scopes: &scopes, Resources: &resources}
	if args.Description != nil {
		body.Description = nullable.NewNullableWithValue(*args.Description)
	}
	if args.Tenant != nil {
		tenant, err := uuid.Parse(*args.Tenant)
		if err != nil {
			return infer.CreateResponse[RoleState]{}, fmt.Errorf("lock: tenant must be a UUID")
		}
		body.Tenant = &tenant
	}
	response, err := infer.GetConfig[Config](ctx).roles.CreateRole(ctx, args.Realm, body)
	if err != nil {
		return infer.CreateResponse[RoleState]{}, requestError("create role", err)
	}
	if response.Data.ID == "" || response.Data.Realm != args.Realm {
		return infer.CreateResponse[RoleState]{}, apiError("create role", http.StatusCreated)
	}
	return infer.CreateResponse[RoleState]{ID: args.Realm + "/" + response.Data.ID, Output: roleState(response.Data)}, nil
}

func (Role) Update(ctx context.Context, req infer.UpdateRequest[RoleArgs, RoleState]) (infer.UpdateResponse[RoleState], error) {
	if req.DryRun {
		state := req.State
		state.RoleArgs = req.Inputs
		return infer.UpdateResponse[RoleState]{Output: state}, nil
	}
	realm, id, err := roleParts(req.ID)
	if err != nil {
		return infer.UpdateResponse[RoleState]{}, err
	}
	args := req.Inputs
	scopes, resources := nonNil(args.Scopes), nonNil(args.Resources)
	response, err := infer.GetConfig[Config](ctx).roles.UpdateRole(ctx, realm, id, management.UpdateRoleData{
		Name: &args.Name, Description: scopeDescription(args.Description), Scopes: &scopes, Resources: &resources,
	})
	if err != nil {
		return infer.UpdateResponse[RoleState]{}, requestError("update role", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.UpdateResponse[RoleState]{}, apiError("update role", http.StatusOK)
	}
	return infer.UpdateResponse[RoleState]{Output: roleState(response.Data)}, nil
}

func (Role) Read(ctx context.Context, req infer.ReadRequest[RoleArgs, RoleState]) (infer.ReadResponse[RoleArgs, RoleState], error) {
	realm, id, err := roleParts(req.ID)
	if err != nil {
		return infer.ReadResponse[RoleArgs, RoleState]{}, err
	}
	response, err := infer.GetConfig[Config](ctx).roles.GetRole(ctx, realm, id)
	if isNotFound(err) {
		return infer.ReadResponse[RoleArgs, RoleState]{}, nil
	}
	if err != nil {
		return infer.ReadResponse[RoleArgs, RoleState]{}, requestError("read role", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.ReadResponse[RoleArgs, RoleState]{}, apiError("read role", http.StatusOK)
	}
	state := roleState(response.Data)
	return infer.ReadResponse[RoleArgs, RoleState]{ID: req.ID, Inputs: state.RoleArgs, State: state}, nil
}

func (Role) Delete(ctx context.Context, req infer.DeleteRequest[RoleState]) (infer.DeleteResponse, error) {
	realm, id, err := roleParts(req.ID)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	_, err = infer.GetConfig[Config](ctx).roles.DeleteRole(ctx, realm, id)
	if err != nil && !isNotFound(err) {
		return infer.DeleteResponse{}, requestError("delete role", err)
	}
	return infer.DeleteResponse{}, nil
}

func roleState(data management.RoleData) RoleState {
	kind := RoleKind(data.Kind)
	args := RoleArgs{
		Realm: data.Realm, Name: data.Name, Kind: &kind,
		Scopes: sortedSet(data.Scopes), Resources: sortedSet(data.Resources),
	}
	if description, err := data.Description.Get(); err == nil {
		args.Description = &description
	}
	if tenant, err := data.Tenant.Get(); err == nil {
		args.Tenant = &tenant
	}
	return RoleState{RoleArgs: args, RoleID: data.ID, Protected: data.Protected}
}

func roleParts(id string) (string, string, error) {
	parts, err := idParts(id, 2)
	if err != nil {
		return "", "", fmt.Errorf("lock: role ID must have the form realm-slug/role-uuid")
	}
	return parts[0], parts[1], nil
}

// idParts splits a slash-separated import ID into exactly n non-empty segments.
func idParts(id string, n int) ([]string, error) {
	parts := strings.Split(id, "/")
	if len(parts) != n {
		return nil, fmt.Errorf("lock: malformed ID %q", id)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, fmt.Errorf("lock: malformed ID %q", id)
		}
	}
	return parts, nil
}

func sortedSet(values []string) []string {
	result := slices.Clone(nonNil(values))
	slices.Sort(result)
	return slices.Compact(result)
}

func isUUID(value string) bool {
	_, err := uuid.Parse(value)
	return err == nil
}
