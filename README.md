# Lock Pulumi Provider

Manage [Lock](https://github.com/use-lock/lock) realms, OAuth clients, protected resources, social login providers, roles, users, and tenants with Pulumi.

## Installation

Install [Pulumi](https://www.pulumi.com/docs/install/) and Node.js 22 or later, then add the TypeScript SDK to your Pulumi project:

```sh
npm install @use-lock/pulumi
```

The SDK downloads the matching provider plugin from GitHub Releases. Plugins are available for Linux, macOS, and Windows on amd64 and arm64.

## Quick Start

Configure an existing confidential OAuth client in Lock's master realm. It needs access to the Admin API and Management API, with the scopes listed below. The provider uses this client to obtain and renew tokens as needed.

```sh
pulumi config set baseUrl https://lock.example
pulumi config set clientId YOUR_CLIENT_ID
pulumi config set --secret clientSecret
pulumi config set realmDomain staging.example
```

Use this in your project's `index.ts`:

```typescript
import * as pulumi from "@pulumi/pulumi";
import * as lock from "@use-lock/pulumi";

const config = new pulumi.Config();

const provider = new lock.Provider("lock", {
    baseUrl: config.require("baseUrl"),
    clientId: config.require("clientId"),
    clientSecret: config.requireSecret("clientSecret"),
});

const realm = new lock.Realm("staging", {
    slug: "staging",
    name: "Staging",
    domain: config.require("realmDomain"),
    settings: {
        accessTokenLifetime: 3600,
        passwordMinLength: 14,
    },
}, { provider });

const client = new lock.Client("backend", {
    realm: realm.slug,
    name: "Backend service",
    tokenEndpointAuthMethod: "client_secret_basic",
    grantTypes: ["client_credentials"],
    consentRequired: false,
}, { provider });

export const issuer = realm.issuer;
export const clientId = client.clientId;
export const clientSecret = client.clientSecret;
```

Run `pulumi preview` to inspect the changes, then `pulumi up` to apply them. Client secrets are marked as secret outputs.

## Resource-bound Tokens

By default a client-credentials token is addressed to the realm issuer. To bind it to one of your APIs instead, register the API as a `ProtectedResource` and list its audience in the client's `allowedAudiences`. The client then sends that value as the RFC 8707 `resource` parameter, and the token carries it as `aud`:

```typescript
const docpipe = new lock.ProtectedResource("docpipe", {
    realm: realm.slug,
    identifier: "docpipe",
    name: "Docpipe",
    scopes: {
        "documents:read": { description: "Read documents" },
    },
}, { provider });

const worker = new lock.Client("docpipe-worker", {
    realm: realm.slug,
    name: "Docpipe worker",
    tokenEndpointAuthMethod: "client_secret_basic",
    grantTypes: ["client_credentials"],
    consentRequired: false,
    allowedAudiences: [pulumi.interpolate`${realm.issuer}/${docpipe.identifier}`],
}, { provider });
```

An audience is spelled exactly as the client requests it:

| `ProtectedResource` identifier | Allowed audience, `resource` and `aud` (issuer `https://lock.example`) |
| --- | --- |
| `docpipe` (relative, a bare path segment) | `https://lock.example/docpipe` |
| `https://docpipe.example` (absolute) | `https://docpipe.example` |

The realm issuer itself is also a valid audience. Lock rejects an entry that is neither the issuer nor a registered resource of the realm, so declare the `ProtectedResource` in the same program; referencing its outputs orders the two correctly. A client may still hold an audience whose resource was deleted later. Lock compares values as exact strings: a relative identifier has no leading slash (Lock rejects one), so join it to the issuer with a single `/`; add no trailing slash, and list each audience once.

## Realm Themes

A realm's `theme` sets how its sign-in screens, account page and emails look. `values` holds the theme settings by name: Lattice tokens such as `--lt-primary`, and settings such as `logo-url`. Files the realm serves itself are `RealmThemeAsset` resources, and a setting names one as `asset:<name>`:

```typescript
const realm = new lock.Realm("staging", {
    slug: "staging",
    name: "Staging",
    domain: config.require("realmDomain"),
    theme: {
        appearance: "dark",
        values: {
            "--lt-primary": "#3366cc",
            "--lt-font-sans": "'Example Text', Georgia, serif",
            "logo-url": "asset:wordmark.svg",
            "background-image-url": "https://cdn.example.com/art.webp",
        },
        fontFaces: [{ family: "Example Text", file: "asset:example-text.woff2", weight: 400, style: "normal" }],
    },
}, { provider });

for (const name of ["wordmark.svg", "example-text.woff2"]) {
    new lock.RealmThemeAsset(name, {
        realm: realm.slug,
        name,
        source: new pulumi.asset.FileAsset(`assets/${name}`),
    }, { provider });
}
```

Pulumi uploads a file again when its contents change. Lock accepts PNG, JPEG, WebP, SVG and WOFF2 up to 5 MB, and the file's name decides its type.

The theme can name a file before it exists, which is what lets the realm be created first. A setting whose file is missing renders without it. Removing a value, or the whole `theme`, puts what it managed back to the instance's look. Values the program does not manage stay as they are, such as those set in the console. The master realm takes no theme.

## Roles and Tenants

A `Role` grants scopes of the realm's protected resources, either by scope value (`scopes`) or for every scope of a resource, including scopes declared later (`resources`). Both lists are authoritative.

In a realm with `settings.tenancy` enabled, users are grouped into tenants. A token then carries at most one active tenant, requested with the `tenant:{slug}` scope, and resource scopes come only from the user's realm roles and their roles in that tenant. The role `kind` says where a role applies:

| `kind` | Applies |
| --- | --- |
| `realm` (default) | Across the realm |
| `tenant_preset` | In every tenant, when given to a member |
| `tenant_owner` | In every tenant, and given to whoever creates one |
| `tenant` | In one tenant, named by `tenant` |

```typescript
const realm = new lock.Realm("saas", {
    slug: "saas",
    name: "SaaS",
    domain: "saas.example",
    settings: { tenancy: true, tenantOnRegistration: true },
}, { provider });

const api = new lock.ProtectedResource("api", {
    realm: realm.slug,
    identifier: "api",
    name: "API",
    scopes: { "projects:read": {}, "projects:write": {} },
}, { provider });

const owner = new lock.Role("owner", {
    realm: realm.slug,
    name: "Owner",
    kind: "tenant_owner",
    resources: [api.resourceId],
}, { provider });

const viewer = new lock.Role("viewer", {
    realm: realm.slug,
    name: "Viewer",
    kind: "tenant_preset",
    scopes: ["projects:read"],
}, { provider, dependsOn: [api] });

const acme = new lock.Tenant("acme", {
    realm: realm.slug,
    name: "Acme",
    slug: "acme",
}, { provider });

new lock.TenantMember("acme-ada", {
    realm: realm.slug,
    tenant: acme.tenantId,
    user: config.require("adaUserId"),
    roles: [viewer.roleId],
}, { provider });
```

Users are created without a password. Lock invites them by email to choose their own, so no credential ends up in the Pulumi state. `roles` lists the realm-wide roles they hold, by `roleId`:

```typescript
const admin = new lock.Role("admin", { realm: realm.slug, name: "admin" }, { provider });

new lock.User("ada", {
    realm: realm.slug,
    email: "ada@example.com",
    name: "Ada",
    roles: [admin.roleId],
}, { provider });
```

A `TenantMember`'s `roles` take the realm's `tenant_preset` and `tenant_owner` roles or `tenant` roles of the same tenant, and replace the member's roles in that tenant. Creating one adopts an existing membership, such as the one a `Tenant`'s `owner` receives. `owner` is only used when the tenant is created. Deleting a `Tenant` removes its memberships and tenant roles. Roles Lock reconciles itself are reported as `protected` and cannot be changed through the API.

## Authentication

`baseUrl` is the master realm issuer, such as `https://lock.example`, without `/api`.

| Provider option | Environment variable | Purpose |
| --- | --- | --- |
| `baseUrl` | `LOCK_BASE_URL` | Master realm issuer |
| `clientId` | `LOCK_CLIENT_ID` | OAuth client ID |
| `clientSecret` | `LOCK_CLIENT_SECRET` | OAuth client secret |
| `tokenEndpointAuthMethod` | `LOCK_TOKEN_ENDPOINT_AUTH_METHOD` | `client_secret_basic` (default) or `client_secret_post` |
| `accessToken` | `LOCK_ACCESS_TOKEN` | Fixed Management API token, as an alternative to client credentials |
| `adminAccessToken` | `LOCK_ADMIN_ACCESS_TOKEN` | Separate Admin API token when using fixed tokens |

Use either client credentials or fixed access tokens. Fixed tokens are not refreshed. If `adminAccessToken` is omitted, `accessToken` is also used for realm administration and must be valid for that audience.

The provider obtains separate scoped tokens for each resource type:

| Resource | Token audience | Required scopes |
| --- | --- | --- |
| `Realm`, `RealmThemeAsset` | `{issuer}/admin-api` | `realms:read realms:write` |
| `Client` | `{issuer}/api` | `clients:read clients:write` |
| `ProtectedResource` | `{issuer}/api` | `resources:read resources:write` |
| `SocialProvider` | `{issuer}/api` | `social-providers:read social-providers:write` |
| `Role` | `{issuer}/api` | `roles:read roles:write` |
| `Tenant`, `TenantMember` | `{issuer}/api` | `tenants:read tenants:write` |
| `User` | `{issuer}/api` | `users:read users:write`, plus `roles:read roles:write` to assign `roles` |

Grant the scopes for the resource types your program manages. Tokens are requested lazily, so unused resource types do not require grants.

## Resources and Imports

| Resource | Import ID |
| --- | --- |
| `lock:index:Realm` | Realm slug, such as `staging` |
| `lock:index:RealmThemeAsset` | `realm-slug/file-name` |
| `lock:index:Client` | `realm-slug/client-id` |
| `lock:index:ProtectedResource` | `realm-slug/resource-uuid` |
| `lock:index:SocialProvider` | `realm-slug/provider-uuid` |
| `lock:index:Role` | `realm-slug/role-uuid` |
| `lock:index:Tenant` | `realm-slug/tenant-uuid` |
| `lock:index:TenantMember` | `realm-slug/tenant-uuid/user-uuid` |
| `lock:index:User` | `realm-slug/user-uuid` |

To adopt an existing resource with an explicit provider, pass its ID through the `import` resource option:

```typescript
const existing = new lock.Realm("existing", {
    slug: "existing",
    name: "Existing realm",
    domain: "existing.example",
}, { provider, import: "existing" });
```

Supply the resource's current values, run `pulumi up`, then remove the `import` option after adoption.

Realm settings are managed only when explicitly supplied. Removing an override stops managing it and keeps the server value. The master realm cannot be managed as a `Realm` resource. Changing a realm's slug replaces the realm and its contents.

Client secrets are available at creation and preserved in state during refresh. Importing a client does not retrieve its existing secret. For social providers, supply credentials as Pulumi secrets; omitted or blank secret fields retain the current value.

## Examples

- [TypeScript: realms, clients, scopes, and Google login](https://github.com/use-lock/pulumi/tree/main/examples/typescript)
- [YAML: realm and client](https://github.com/use-lock/pulumi/tree/main/examples/basic)
- [YAML: realm policies, scopes, and social login](https://github.com/use-lock/pulumi/tree/main/examples/configuration)

The repository examples use a locally built plugin. To run the TypeScript example from a checkout:

```sh
make build
make build-sdk
cd examples/typescript
npm ci
pulumi stack init dev
pulumi config set baseUrl https://lock.example
pulumi config set clientId YOUR_CLIENT_ID
pulumi config set --secret clientSecret
pulumi config set realmDomain staging.example
pulumi config set googleClientId YOUR_GOOGLE_CLIENT_ID
pulumi config set --secret googleClientSecret
pulumi preview
```

## Development

Requires Go matching `go.mod`, Node.js 22 or later, and the Pulumi CLI. CI pins the tool versions used for releases.

```sh
make check      # Go vet, race tests, and formatting checks
make schema     # Build the plugin and regenerate schema.json
make gen-sdk    # Regenerate the TypeScript SDK, metadata, README, and license
make build-sdk  # Compile the npm package
```

Edit provider definitions and `patch-sdk.js` rather than generated SDK files. The root README and license are copied into the SDK and release packages.

## Releases

Release Please opens the version PR. Merging it creates the tag and starts the release workflow, which publishes plugin archives, checksums, the schema, and `@use-lock/pulumi` to npm.

Configure `RELEASE_PLEASE_TOKEN` for the release automation. The npm SDK is published with [trusted publishing](https://docs.npmjs.com/trusted-publishers): `@use-lock/pulumi` trusts the `release.yml` workflow of this repository, so no npm token is stored. To publish the SDK of an existing release again, run the `release` workflow manually with its tag.

When updating the Go client, publish its release first, then update the version in `go.mod` before releasing the provider.

## License

[MIT](https://github.com/use-lock/pulumi/blob/main/LICENSE).
