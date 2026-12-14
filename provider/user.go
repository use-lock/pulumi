package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/use-lock/client-go/management"
)

type User struct{}

type UserArgs struct {
	Realm string   `pulumi:"realm" provider:"replaceOnChanges"`
	Email string   `pulumi:"email"`
	Name  string   `pulumi:"name"`
	Roles []string `pulumi:"roles,optional"`
}

type UserState struct {
	UserArgs
	UserID   string `pulumi:"userId"`
	Verified bool   `pulumi:"verified"`
}

func (r *User) Annotate(a infer.Annotator) {
	a.SetToken("index", "User")
	a.Describe(&r, "A user of a realm and the realm-wide roles they hold. The user is created without a password: Lock invites them by email to choose their own, so no credential is kept in the Pulumi state. Import using realm-slug/user-uuid.")
}

func (r *UserArgs) Annotate(a infer.Annotator) {
	a.Describe(&r.Realm, "Realm slug. Changing it replaces the user.")
	a.Describe(&r.Email, "Email address, unique within the realm. The invitation goes to it.")
	a.Describe(&r.Name, "Display name of the user.")
	a.Describe(&r.Roles, "UUIDs of the realm-wide roles the user holds (a Role's roleId of kind `realm`). Authoritative: omitting it or using an empty list takes all realm roles away. Tenant roles are managed with TenantMember. Assigning them needs the roles:read roles:write scopes besides the users scopes.")
}

func (r *UserState) Annotate(a infer.Annotator) {
	a.Describe(&r.UserID, "UUID of the user, as used in TenantMember and Tenant owner.")
	a.Describe(&r.Verified, "Whether the user has verified their email address, which they do by accepting the invitation.")
}

func (User) Check(ctx context.Context, req infer.CheckRequest) (infer.CheckResponse[UserArgs], error) {
	args, failures, err := infer.DefaultCheck[UserArgs](ctx, req.NewInputs)
	if err != nil {
		return infer.CheckResponse[UserArgs]{Inputs: args, Failures: failures}, err
	}
	args.Roles = sortedSet(args.Roles)
	for _, role := range args.Roles {
		if !isUUID(role) {
			failures = append(failures, p.CheckFailure{Property: "roles", Reason: fmt.Sprintf("%q is not a UUID", role)})
		}
	}
	return infer.CheckResponse[UserArgs]{Inputs: args, Failures: failures}, nil
}

func (User) Create(ctx context.Context, req infer.CreateRequest[UserArgs]) (infer.CreateResponse[UserState], error) {
	if req.DryRun {
		return infer.CreateResponse[UserState]{Output: UserState{UserArgs: req.Inputs}}, nil
	}
	args := req.Inputs
	client := infer.GetConfig[Config](ctx).users
	response, err := client.CreateUser(ctx, args.Realm, management.CreateUserData{
		Email: openapi_types.Email(args.Email), Name: args.Name,
	})
	if err != nil {
		return infer.CreateResponse[UserState]{}, requestError("create user", err)
	}
	if response.Data.ID == "" || response.Data.Realm != args.Realm {
		return infer.CreateResponse[UserState]{}, apiError("create user", http.StatusCreated)
	}
	id := args.Realm + "/" + response.Data.ID
	state, err := syncUserRoles(ctx, args, response.Data.ID)
	if err != nil {
		// The user exists; hand Pulumi its ID so a retry updates the roles
		// instead of creating the user a second time.
		return infer.CreateResponse[UserState]{ID: id, Output: userState(response.Data)}, infer.ResourceInitFailedError{Reasons: []string{err.Error()}}
	}
	return infer.CreateResponse[UserState]{ID: id, Output: state}, nil
}

func (User) Update(ctx context.Context, req infer.UpdateRequest[UserArgs, UserState]) (infer.UpdateResponse[UserState], error) {
	if req.DryRun {
		state := req.State
		state.UserArgs = req.Inputs
		return infer.UpdateResponse[UserState]{Output: state}, nil
	}
	realm, id, err := userParts(req.ID)
	if err != nil {
		return infer.UpdateResponse[UserState]{}, err
	}
	args := req.Inputs
	email := openapi_types.Email(args.Email)
	response, err := infer.GetConfig[Config](ctx).users.UpdateUser(ctx, realm, id, management.UpdateUserData{Email: &email, Name: &args.Name})
	if err != nil {
		return infer.UpdateResponse[UserState]{}, requestError("update user", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.UpdateResponse[UserState]{}, apiError("update user", http.StatusOK)
	}
	state, err := syncUserRoles(ctx, args, id)
	return infer.UpdateResponse[UserState]{Output: state}, err
}

func (User) Read(ctx context.Context, req infer.ReadRequest[UserArgs, UserState]) (infer.ReadResponse[UserArgs, UserState], error) {
	realm, id, err := userParts(req.ID)
	if err != nil {
		return infer.ReadResponse[UserArgs, UserState]{}, err
	}
	response, err := infer.GetConfig[Config](ctx).users.GetUser(ctx, realm, id)
	if isNotFound(err) {
		return infer.ReadResponse[UserArgs, UserState]{}, nil
	}
	if err != nil {
		return infer.ReadResponse[UserArgs, UserState]{}, requestError("read user", err)
	}
	if response.Data.ID != id || response.Data.Realm != realm {
		return infer.ReadResponse[UserArgs, UserState]{}, apiError("read user", http.StatusOK)
	}
	state := userState(response.Data)
	return infer.ReadResponse[UserArgs, UserState]{ID: req.ID, Inputs: state.UserArgs, State: state}, nil
}

func (User) Delete(ctx context.Context, req infer.DeleteRequest[UserState]) (infer.DeleteResponse, error) {
	realm, id, err := userParts(req.ID)
	if err != nil {
		return infer.DeleteResponse{}, err
	}
	_, err = infer.GetConfig[Config](ctx).users.DeleteUser(ctx, realm, id)
	if err != nil && !isNotFound(err) {
		return infer.DeleteResponse{}, requestError("delete user", err)
	}
	return infer.DeleteResponse{}, nil
}

// syncUserRoles replaces the user's realm roles and reads the user back, so
// the state holds the roles Lock actually granted. Lock guards the user roles
// route with the roles scopes, so the roles client assigns them.
func syncUserRoles(ctx context.Context, args UserArgs, id string) (UserState, error) {
	config := infer.GetConfig[Config](ctx)
	roles := make([]openapi_types.UUID, 0, len(args.Roles))
	for _, role := range args.Roles {
		parsed, err := uuid.Parse(role)
		if err != nil {
			return UserState{}, fmt.Errorf("lock: role %q is not a UUID", role)
		}
		roles = append(roles, parsed)
	}
	if _, err := config.roles.SyncUserRoles(ctx, args.Realm, id, management.SyncUserRolesData{Roles: &roles}); err != nil {
		return UserState{}, requestError("update user roles", err)
	}
	response, err := config.users.GetUser(ctx, args.Realm, id)
	if err != nil {
		return UserState{}, requestError("read user", err)
	}
	if response.Data.ID != id || response.Data.Realm != args.Realm {
		return UserState{}, apiError("read user", http.StatusOK)
	}
	return userState(response.Data), nil
}

func userState(data management.UserData) UserState {
	roles := make([]string, 0, len(data.Roles))
	for _, role := range data.Roles {
		roles = append(roles, role.ID)
	}
	return UserState{
		UserArgs: UserArgs{Realm: data.Realm, Email: data.Email, Name: data.Name, Roles: sortedSet(roles)},
		UserID:   data.ID,
		Verified: isSet(data.EmailVerifiedAt),
	}
}

func isSet(value nullable.Nullable[string]) bool {
	v, err := value.Get()
	return err == nil && v != ""
}

func userParts(id string) (string, string, error) {
	parts, err := idParts(id, 2)
	if err != nil {
		return "", "", fmt.Errorf("lock: user ID must have the form realm-slug/user-uuid")
	}
	return parts[0], parts[1], nil
}
