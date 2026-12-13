package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/use-lock/client-go/management"
)

type Tenant struct{}

type TenantArgs struct {
	Realm string  `pulumi:"realm" provider:"replaceOnChanges"`
	Name  string  `pulumi:"name"`
	Slug  string  `pulumi:"slug"`
	Owner *string `pulumi:"owner,optional"`
}

type TenantState struct {
	TenantArgs
	TenantID string `pulumi:"tenantId"`
	Personal bool   `pulumi:"personal"`
}

func (r *Tenant) Annotate(a infer.Annotator) {
	a.SetToken("index", "Tenant")
	a.Describe(&r, "A tenant in a realm with tenancy. Deleting it removes its memberships and tenant roles. Import using realm-slug/tenant-uuid.")
}

func (r *TenantArgs) Annotate(a infer.Annotator) {
	a.Describe(&r.Realm, "Slug of a realm with tenancy enabled. Changing it replaces the tenant.")
	a.Describe(&r.Name, "Human readable name of the tenant.")
	a.Describe(&r.Slug, "Lowercase slug, unique within the realm, that names the tenant in the `tenant:{slug}` scope. Tokens already issued keep the old scope until they are refreshed.")
	a.Describe(&r.Owner, "UUID of a realm user who becomes the first member and holds the realm's tenant_owner roles. Only used when the tenant is created; manage later members with TenantMember.")
}

func (r *TenantState) Annotate(a infer.Annotator) {
	a.Describe(&r.TenantID, "UUID of the tenant, as used by TenantMember and tenant roles.")
	a.Describe(&r.Personal, "Whether Lock created the tenant for a user at registration.")
}

func (Tenant) Check(ctx context.Context, req infer.CheckRequest) (infer.CheckResponse[TenantArgs], error) {
	args, failures, err := infer.DefaultCheck[TenantArgs](ctx, req.NewInputs)
	if err == nil && args.Owner != nil && !isUUID(*args.Owner) {
		failures = append(failures, p.CheckFailure{Property: "owner", Reason: "owner must be a user UUID"})
	}
	return infer.CheckResponse[TenantArgs]{Inputs: args, Failures: failures}, err
}

func (Tenant) Create(ctx context.Context, req infer.CreateRequest[TenantArgs]) (infer.CreateResponse[TenantState], error) {
	if req.DryRun {
		return infer.CreateResponse[TenantState]{Output: TenantState{TenantArgs: req.Inputs}}, nil
	}
	args := req.Inputs
	body := management.CreateTenantData{Name: args.Name, Slug: &args.Slug}
	if args.Owner != nil {
		owner, err := uuid.Parse(*args.Owner)
		if err != nil {
			return infer.CreateResponse[TenantState]{}, fmt.Errorf("lock: owner must be a user UUID")
		}
		body.Owner = &owner
	}
	response, err := infer.GetConfig[Config](ctx).tenants.CreateTenant(ctx, args.Realm, body)
	if err != nil {
		return infer.CreateResponse[TenantState]{}, requestError("create tenant", err)
	}
	if response.Data.ID == "" || response.Data.Realm != args.Realm {
		return infer.CreateResponse[TenantState]{}, apiError("create tenant", http.StatusCreated)
	}
	return infer.CreateResponse[TenantState]{ID: args.Realm + "/" + response.Data.ID, Output: tenantState(response.Data, args.Owner)}, nil
}

func (Tenant) Update(ctx context.Context, req infer.UpdateRequest[TenantArgs, TenantState]) (infer.UpdateResponse[TenantState], error) {
	if req.DryRun {
		state := req.State
		state.TenantArgs = req.Inputs
		return infer.UpdateResponse[TenantState]{Output: state}, nil
	}
	realm, id, err := tenantParts(req.ID)
	if err != nil {
		return infer.UpdateResponse[TenantState]{}, err
	}
	args := req.Inputs
	response, err := infer.GetConfig[Config](ctx).tenants.UpdateTenant(ctx, realm, id, management.UpdateTenantData{Name: &args.Name, Slug: &args.Slug})
	if err != nil {
		return infer.UpdateResponse[TenantState]{}, requestError("update tenant", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.UpdateResponse[TenantState]{}, apiError("update tenant", http.StatusOK)
	}
	return infer.UpdateResponse[TenantState]{Output: tenantState(response.Data, args.Owner)}, nil
}

func (Tenant) Read(ctx context.Context, req infer.ReadRequest[TenantArgs, TenantState]) (infer.ReadResponse[TenantArgs, TenantState], error) {
	realm, id, err := tenantParts(req.ID)
	if err != nil {
		return infer.ReadResponse[TenantArgs, TenantState]{}, err
	}
	response, err := infer.GetConfig[Config](ctx).tenants.GetTenant(ctx, realm, id)
	if isNotFound(err) {
		return infer.ReadResponse[TenantArgs, TenantState]{}, nil
	}
	if err != nil {
		return infer.ReadResponse[TenantArgs, TenantState]{}, requestError("read tenant", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.ReadResponse[TenantArgs, TenantState]{}, apiError("read tenant", http.StatusOK)
	}
	// The API does not report who created the tenant, so the owner input is kept as written.
	state := tenantState(response.Data, req.Inputs.Owner)
	return infer.ReadResponse[TenantArgs, TenantState]{ID: req.ID, Inputs: state.TenantArgs, State: state}, nil
}

func (Tenant) Delete(ctx context.Context, req infer.DeleteRequest[TenantState]) (infer.DeleteResponse, error) {
	realm, id, err := tenantParts(req.ID)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	_, err = infer.GetConfig[Config](ctx).tenants.DeleteTenant(ctx, realm, id)
	if err != nil && !isNotFound(err) {
		return infer.DeleteResponse{}, requestError("delete tenant", err)
	}
	return infer.DeleteResponse{}, nil
}

func tenantState(data management.TenantData, owner *string) TenantState {
	return TenantState{
		TenantArgs: TenantArgs{Realm: data.Realm, Name: data.Name, Slug: data.Slug, Owner: owner},
		TenantID:   data.ID,
		Personal:   data.Personal,
	}
}

func tenantParts(id string) (string, string, error) {
	parts, err := idParts(id, 2)
	if err != nil {
		return "", "", fmt.Errorf("lock: tenant ID must have the form realm-slug/tenant-uuid")
	}
	return parts[0], parts[1], nil
}
