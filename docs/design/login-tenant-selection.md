# az login: tenant-first selection and inline MFA tenant sign-in

## Purpose

After sign-in, `az login` must choose one default subscription out of every tenant the user can reach. Two problems come up in large estates:

1. A flat list of dozens of subscriptions across many tenants is hard to scan.
2. Some tenants refuse the silent token the initial sign-in produced (MFA / Conditional Access). Their subscriptions cannot be listed until the user signs in to that tenant.

## Difference from Python azure-cli

| | Python azure-cli | This CLI |
|---|---|---|
| Picker | One flat numbered table of subscriptions and tenants, shown when stdin and stdout are terminals; with `--subscription` or `--skip-subscription-discovery` only when more than one subscription matches (`profile/_subscription_selector.py`, `profile/custom.py`) | Flat picker for 10 or fewer subscriptions; tenant picker, then subscription picker, above that or with `--tenant-selection`. Same terminal and filter rules |
| `--tenant-selection` | Does not exist | Forces the two-step picker |
| Tenants needing interaction | Skipped with a warning to run `az login --tenant TENANT_ID` (`azure-cli-core/_profile.py`); every tenant where authentication failed is listed under that hint | MFA (`AADSTS50076`), sign-in-frequency expiry (`AADSTS70043`) and broker interaction-required statuses are listed in the picker; choosing one starts an interactive sign-in inline. Any other failure (e.g. `AADSTS50079`, `AADSTS50158`, `AADSTS65001`, `AADSTS53003`) is dropped with a warning. With no terminal, `--subscription` or `--skip-subscription-discovery`, they are skipped with Python's hint. With `--use-azure-cli`, choosing such a tenant only retries the borrowed Azure CLI token; run the Python `az login --tenant` first |
| `--subscription` matching several subscriptions, no terminal | First match becomes the default | Error that lists the matching IDs |
| `--claims-challenge` with the WAM broker | Sent to WAM | Sign-in goes through the browser instead; `--broker always` with it is an error |

Same as Python: `--tenant`/`-t` (domain resolved through `<authority>/<tenant>/v2.0/.well-known/openid-configuration`, sign-in at that tenant's authority, only its subscriptions listed), `--subscription`/`-s` (case-insensitive ID or name), `--skip-subscription-discovery`/`--skip-sub`, `--allow-no-subscriptions`, `--scope`, `--claims-challenge`, `--use-device-code` and the automatic device code fallback, the non-terminal default (requested subscription, else the previous default if still present, else the first Enabled one), and the discovery warnings for empty tenants and duplicate subscriptions.

Not implemented here, though Python has them: service principal, managed identity, Cloud Shell's automatic login (`--identity` in Cloud Shell), merging the new subscriptions with those of earlier logins.

## Flow

```
Login (internal/auth/login.go)
  |
  +- usage checks; --tenant domain -> resolveTenant (OIDC issuer)
  +- pick auth mode (azure-cli | broker | browser); no browser -> device code
  +- previousDefaultSubscription, delete profile
  +- azure.SetLoginOptions{Tenant, Scopes, Claims}
  +- azure.BaseCredential + azure.Authenticate   (authority = tenant or organizations)
  +- discoverSubscriptions
  |     no --tenant:  azure.DiscoverAllSubscriptions  -> []TenantInfo
  |        per tenant: list subscriptions silently
  |          needsInteractiveAuth(err)  -> TenantInfo{NeedsMFA: true}
  |          subs found                 -> TenantInfo{Subscriptions}
  |          none found                 -> TenantInfo{} + empty-tenant warning
  |          other error                -> logged, tenant dropped
  |     --tenant:     DiscoverTenantSubscriptions(TenantCredential(tenant))
  |     --skip-sub:   GetSubscription (one GET) or nothing (bare mode)
  +- split into activeTenants / mfaTenants; empty tenants get a tenant level
  |  account with --allow-no-subscriptions or in bare mode, else are dropped
  |
  +- --subscription?  matchSubscriptions (case-insensitive) -------------+
  |     1 match: use it; >1: picker if terminal, else error             |
  +- no terminal or --skip-sub?  pickDefaultSubscription --------------+
  +- forceTenantSelection || subs > subscriptionThreshold (10)?       |
  |     yes: promptForTenant -> [NeedsMFA: authenticateMFATenant]     |
  |          -> promptForSubscriptionInTenant                          |
  |     no:  promptForSubscriptionFlatWithMFA                         |
  +- mark IsDefault, config.Save(Profile) <----------------------------+
```

## Key code

- `internal/auth/commands.go` `NewLoginCommand`: flags `--tenant-selection`, `--tenant`/`-t`, `--subscription`/`-s` (shadows the root persistent `--subscription`, as Python hides the global one), `--skip-subscription-discovery` (`--skip-sub` through a flag normalize function), `--allow-no-subscriptions`, `--scope`, `--claims-challenge`, `--use-device-code`, `--use-azure-cli`, `--broker`.
- `internal/auth/broker_mode.go` `resolveBrokerMode`: `--broker`, then `AZURE_CORE_ENABLE_BROKER_ON_WINDOWS`, then `[core] enable_broker_on_windows` in `$AZURE_CONFIG_DIR/config` (default `~/.azure/config`, read by `readConfigValue`), then auto.
- `internal/auth/login.go`
  - `subscriptionThreshold = 10`; `useTenantSelection := ForceTenantSelection || len(allSubscriptions) > subscriptionThreshold`. The count covers active tenants only, not MFA tenants.
  - `canShowSelector`: stdin and stdout are terminals (`golang.org/x/term`).
  - `canLaunchBrowser`: false on Linux with neither `DISPLAY` nor `WAYLAND_DISPLAY`, with `CODESPACES=true`, or with `ACC_CLOUD` set (Cloud Shell, which also prints Python's Cloud Shell warning).
  - `resolveTenant`, `discoverSubscriptions`, `classifyTenants`, `matchSubscriptions`, `pickDefaultSubscription`, `tenantLevelAccount`, `keepSubscriptions`: helpers with unit tests.
  - `promptForTenant`, `promptForSubscriptionInTenant`, `promptForSubscriptionFlatWithMFA`, `authenticateMFATenant`: the pickers and the inline MFA sign-in.
- `pkg/azure/msalauth.go`: `LoginOptions`/`SetLoginOptions`; `NewMSALInteractiveCredential` uses the tenant authority; `Authenticate` sends `--scope` and the decoded claims (`public.WithClaims`) to `AcquireTokenInteractive` or `AcquireTokenByDeviceCode`.
- `pkg/azure/broker.go`: the WAM sign-in uses the tenant authority and `--scope`; every WAM request carries `msal_request_type=consumer_passthrough` (MSAL Python's `enable_msa_passthrough`).
- `pkg/azure/discovery.go`: `Authenticate`, `DiscoverAllSubscriptions`, `DiscoverTenantSubscriptions`, `GetSubscription`, `AuthenticateForTenant`, `TenantIDName`.

## Decisions

- Threshold of 10 keeps small estates one step; the tenant step only appears when the flat list stops being scannable. `--tenant-selection` exists for users who want it regardless.
- MFA tenants are surfaced rather than skipped (Python's behaviour) so the user does not need a second `az login --tenant` round trip. The cost is that the picker offers entries whose subscription count is unknown. Without a terminal they are skipped with Python's warning.
- `--tenant` signs in at the tenant authority, as Python does, so a tenant whose MFA or Conditional Access blocks the `organizations` token still works with `--subscription`.
- An ambiguous `--subscription` name with no terminal is an error rather than Python's silent first match, so scripts do not pick a subscription by accident.
- `--subscription` bypasses all prompts unless it matches more than one subscription. If it does not match and MFA tenants exist, the error says to run `az login --tenant <id>` and lists them. MFA tenants are never signed in automatically.

## Edge cases and limitations

- Error when no active tenants and no MFA tenants exist: "no tenants with subscriptions found". Tenants where listing failed for other reasons are dropped, with a warning.
- Two-step path: subscriptions from an MFA tenant signed in during the picker are appended to the saved profile.
- Flat path: the recursive call does not update the caller's `activeTenants`, so only the selected subscription from a newly signed-in tenant is added to the saved profile (`Login` appends it if missing); that tenant's other subscriptions are not saved.
- In azure-cli mode there is no browser flow; if the tenant still needs interaction the error surfaces from `AuthenticateForTenant`/discovery.
- Cancelling a picker returns an error (`failed to select tenant` / `failed to select subscription`).
- A tenant level account uses the tenant ID as its subscription ID, as in Python. ARM commands against it fail; commands that need only a tenant, such as `az account get-access-token --tenant`, still work.

## Tests

- `internal/auth/login_test.go`: `TestMatchSubscriptions`, `TestPickDefaultSubscription`, `TestTenantLevelAccount`, `TestKeepSubscriptions`, `TestClassifyTenants`, `TestCanLaunchBrowser`, `TestResolveTenant`, `TestDiscoverSubscriptionsBareMode`, `TestLoginUsageErrors`, `TestLoginFlags`.
- `internal/auth/broker_mode_test.go`: `TestResolveBrokerMode`, `TestReadConfigValue`, `TestBrokerConfigValueUsesAzureConfigDir`.
- `pkg/azure/login_options_test.go`: `TestLoginAuthority`, `TestWithMSAPassthrough`.
- `pkg/azure/discovery_test.go`: `TestNeedsInteractiveAuth`.
- The prompts, the sign-in flows and `AuthenticateForTenant` have no automated tests; verify by hand against a tenant with MFA Conditional Access.
