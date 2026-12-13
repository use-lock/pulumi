package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/oapi-codegen/nullable"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/use-lock/client-go/management"
)

type TenantMember struct{}

type TenantMemberArgs struct {
	Realm  string   `pulumi:"realm" provider:"replaceOnChanges"`
	Tenant string   `pulumi:"tenant" provider:"replaceOnChanges"`
	User   string   `pulumi:"user" provider:"replaceOnChanges"`
	Roles  []string `pulumi:"roles,optional"`
}

type TenantMemberState struct {
	TenantMemberArgs
	Email string `pulumi:"email"`
	Name  string `pulumi:"name"`
}

func (r *TenantMember) Annotate(a infer.Annotator) {
	a.SetToken("index", "TenantMember")
	a.Describe(&r, "A realm user's membership in a tenant and the roles they hold there. Creating it adopts an existing membership, such as the one a Tenant's owner gets, and replaces its roles. Import using realm-slug/tenant-uuid/user-uuid.")
}

func (r *TenantMemberArgs) Annotate(a infer.Annotator) {
	a.Describe(&r.Realm, "Realm slug. Changing it replaces the membership.")
	a.Describe(&r.Tenant, "UUID of the tenant, such as a Tenant's tenantId. Changing it replaces the membership.")
	a.Describe(&r.User, "UUID of a user of the realm. Changing it replaces the membership.")
	a.Describe(&r.Roles, "UUIDs of the roles the member holds in the tenant (a Role's roleId): the realm's tenant_preset and tenant_owner roles, or tenant roles of this tenant. Authoritative: omitting it or using an empty list leaves the member without roles.")
}

func (r *TenantMemberState) Annotate(a infer.Annotator) {
	a.Describe(&r.Email, "Email address of the user.")
	a.Describe(&r.Name, "Display name of the user.")
}

func (TenantMember) Check(ctx context.Context, req infer.CheckRequest) (infer.CheckResponse[TenantMemberArgs], error) {
	args, failures, err := infer.DefaultCheck[TenantMemberArgs](ctx, req.NewInputs)
	if err != nil {
		return infer.CheckResponse[TenantMemberArgs]{Inputs: args, Failures: failures}, err
	}
	args.Roles = sortedSet(args.Roles)
	if args.Tenant != "" && !isUUID(args.Tenant) {
		failures = append(failures, p.CheckFailure{Property: "tenant", Reason: "tenant must be a UUID"})
	}
	if args.User != "" && !isUUID(args.User) {
		failures = append(failures, p.CheckFailure{Property: "user", Reason: "user must be a UUID"})
	}
	for _, role := range args.Roles {
		if !isUUID(role) {
			failures = append(failures, p.CheckFailure{Property: "roles", Reason: fmt.Sprintf("%q is not a UUID", role)})
		}
	}
	return infer.CheckResponse[TenantMemberArgs]{Inputs: args, Failures: failures}, nil
}

func (TenantMember) Create(ctx context.Context, req infer.CreateRequest[TenantMemberArgs]) (infer.CreateResponse[TenantMemberState], error) {
	if req.DryRun {
		return infer.CreateResponse[TenantMemberState]{Output: TenantMemberState{TenantMemberArgs: req.Inputs}}, nil
	}
	args := req.Inputs
	state, err := putTenantMember(ctx, args)
	if err != nil {
		return infer.CreateResponse[TenantMemberState]{}, err
	}
	return infer.CreateResponse[TenantMemberState]{ID: args.Realm + "/" + args.Tenant + "/" + args.User, Output: state}, nil
}

func (TenantMember) Update(ctx context.Context, req infer.UpdateRequest[TenantMemberArgs, TenantMemberState]) (infer.UpdateResponse[TenantMemberState], error) {
	if req.DryRun {
		state := req.State
		state.TenantMemberArgs = req.Inputs
		return infer.UpdateResponse[TenantMemberState]{Output: state}, nil
	}
	if _, _, _, err := tenantMemberParts(req.ID); err != nil {
		return infer.UpdateResponse[TenantMemberState]{}, err
	}
	state, err := putTenantMember(ctx, req.Inputs)
	return infer.UpdateResponse[TenantMemberState]{Output: state}, err
}

func (TenantMember) Read(ctx context.Context, req infer.ReadRequest[TenantMemberArgs, TenantMemberState]) (infer.ReadResponse[TenantMemberArgs, TenantMemberState], error) {
	realm, tenant, user, err := tenantMemberParts(req.ID)
	if err != nil {
		return infer.ReadResponse[TenantMemberArgs, TenantMemberState]{}, err
	}
	response, err := infer.GetConfig[Config](ctx).tenants.GetTenantMember(ctx, realm, tenant, user)
	if isNotFound(err) {
		return infer.ReadResponse[TenantMemberArgs, TenantMemberState]{}, nil
	}
	if err != nil {
		return infer.ReadResponse[TenantMemberArgs, TenantMemberState]{}, requestError("read tenant member", err)
	}
	if response.Data.User != user {
		return infer.ReadResponse[TenantMemberArgs, TenantMemberState]{}, apiError("read tenant member", http.StatusOK)
	}
	state := tenantMemberState(realm, tenant, response.Data)
	return infer.ReadResponse[TenantMemberArgs, TenantMemberState]{ID: req.ID, Inputs: state.TenantMemberArgs, State: state}, nil
}

func (TenantMember) Delete(ctx context.Context, req infer.DeleteRequest[TenantMemberState]) (infer.DeleteResponse, error) {
	realm, tenant, user, err := tenantMemberParts(req.ID)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	_, err = infer.GetConfig[Config](ctx).tenants.DeleteTenantMember(ctx, realm, tenant, user)
	if err != nil && !isNotFound(err) {
		return infer.DeleteResponse{}, requestError("delete tenant member", err)
	}
	return infer.DeleteResponse{}, nil
}

func putTenantMember(ctx context.Context, args TenantMemberArgs) (TenantMemberState, error) {
	roles := nullable.NewNullableWithValue(nonNil(args.Roles))
	response, err := infer.GetConfig[Config](ctx).tenants.PutTenantMember(ctx, args.Realm, args.Tenant, args.User, management.UpdateMembershipData{Roles: roles})
	if err != nil {
		return TenantMemberState{}, requestError("update tenant member", err)
	}
	if response.Data.User != args.User {
		return TenantMemberState{}, apiError("update tenant member", http.StatusOK)
	}
	return tenantMemberState(args.Realm, args.Tenant, response.Data), nil
}

func tenantMemberState(realm, tenant string, data management.TenantMemberData) TenantMemberState {
	roles := make([]string, 0, len(data.Roles))
	for _, role := range data.Roles {
		roles = append(roles, role.ID)
	}
	return TenantMemberState{
		TenantMemberArgs: TenantMemberArgs{Realm: realm, Tenant: tenant, User: data.User, Roles: sortedSet(roles)},
		Email:            data.Email,
		Name:             data.Name,
	}
}

func tenantMemberParts(id string) (string, string, string, error) {
	parts, err := idParts(id, 3)
	if err != nil {
		return "", "", "", fmt.Errorf("lock: tenant member ID must have the form realm-slug/tenant-uuid/user-uuid")
	}
	return parts[0], parts[1], parts[2], nil
}
