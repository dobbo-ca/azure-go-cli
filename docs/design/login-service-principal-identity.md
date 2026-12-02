# Design: service principal and managed identity login

Status: draft (auth-parity, phase 1). Reference: Python azure-cli `main` at 2026-12-01
(`_profile.py`, `auth/identity.py`, `auth/msal_credentials.py`,
`command_modules/profile/{__init__.py,custom.py}`).

## Why

The Go CLI only signs in users. CI (GitHub `azure/login` with OIDC, pipelines with a
client secret or certificate) and Azure-hosted workloads (VMs, AKS pods, App Service)
need `az login --service-principal` and `az login --identity`. Today they cannot use
this CLI at all, and every token call for a profile without an `AuthenticationRecord`
fails with "no authentication record found" (`pkg/azure/multicred.go`).

## Goals

- `az login --service-principal -u <appId> -t <tenant>` with one of:
  `-p/--password <secret>`, `--certificate <pem>` (`--use-cert-sn-issuer` sends x5c),
  `--federated-token <jwt>`.
- `az login --identity` / `-i`, optionally with exactly one of `--client-id`,
  `--object-id`, `--resource-id`.
- Usage errors with Python's exact text (`custom.py` login quick checks,
  `ManagedIdentityAuth.parse_ids`).
- Profile entries shaped like Python's: `user.type = "servicePrincipal"`,
  `user.name = <appId>` (SP) or `systemAssignedIdentity` / `userAssignedIdentity` (MI),
  `user.assignedIdentityInfo = "MSI" | "MSIClient-<id>" | "MSIObject-<id>" |
  "MSIResource-<id>"`, `user.useCertSNIssuerAuth = true` when set.
- Every token consumer (`GetCredential`, `az account get-access-token`,
  `az aks get-token`, ARM clients) works for SP and MI profiles.
- `az logout` and `az account clear` remove our stored SP secrets.

## Non-goals

- Cloud Shell login (`login_in_cloud_shell`), `--scope`, `--claims-challenge`,
  `--skip-subscription-discovery`, username/password user login (deprecated in Python).
- Persistent on-disk caching of SP/MI access tokens. Each process asks Entra/IMDS once
  per scope (azidentity caches in memory for the process).
- Encryption of the secret store (Python encrypts only on Windows; we match its
  plain-text behaviour on other platforms everywhere, with 0600).

## Anti-goals

- Touching the Python CLI's files. We never read or write `service_principal_entries.*`;
  our store is Go-only.
- Persisting a secret before a token has been acquired with it.
- Prompts in SP/MI flows when no TTY is attached (they run in CI).

## Approaches considered

1. **azidentity credentials (chosen).** `ClientSecretCredential`,
   `ClientCertificateCredential` (`SendCertificateChain` = `--use-cert-sn-issuer`),
   `ClientAssertionCredential`, `ManagedIdentityCredential` (ClientID / ObjectID /
   ResourceID). All are in the azidentity v1.14 we already ship. Small code, no new
   deps. Cost: no persisted token cache, so one extra token request per process.
2. **MSAL `confidential.Client` with our shared file cache.** Matches Python's caching,
   but we would hand-roll cert/x5c/assertion plumbing and an IMDS client that azidentity
   already provides. Rejected: more code for a cache CI rarely benefits from.
3. **Environment-only (`DefaultAzureCredential`).** No login step, no profile. Rejected:
   not Python-compatible, and `az account show`/subscription selection would not work.

## Design

```
az login --service-principal ...            az login --identity ...
        |                                           |
  build SP entry (secret|cert|assertion)      parse ids -> (MSI*, value)
        |                                           |
  credential.GetToken(ARM)  -- fail => no write     credential.GetToken(ARM)
        |                                           |  tenant = JWT "tid"
  spstore.Save(entry)  (0600, Go-only file)         |
        |                                           |
  list subscriptions in tenant  <-------------------+
        |
  profile: user{name,type=servicePrincipal,[assignedIdentityInfo|useCertSNIssuerAuth]}
```

Token routing (`GetCredentialWithTenantSupport`, phase 2): load profile, take the
default subscription's `user`:

- `type == "servicePrincipal"` and `name` is `systemAssignedIdentity` /
  `userAssignedIdentity` -> managed identity credential from `assignedIdentityInfo`.
- `type == "servicePrincipal"` otherwise -> load entry from the SP store by
  (clientId, tenant) with Python's fallback to the first entry for that client id
  (warning text from `ServicePrincipalStore.load_entry`), build the SP credential.
- else -> existing user path.

Cross-tenant requests for an SP use the same entry with the requested tenant (Python
behaviour; `Load` returns the fallback entry already aimed at the requested tenant).
For MI, a token request for a tenant other than the account's fails with Python's
`For managed identity account, getting access token for non-current tenants is not
supported. The specified tenant must be the current tenant <tenant>` (`_profile.py`
`get_raw_token`); auxiliary tenants are ignored. A `systemAssignedIdentity` account is
routed by `user.name` alone, like Python, so a missing `assignedIdentityInfo` still works.

### Parts

- `pkg/azure/spauth.go` (phase 1): `ServicePrincipalEntry` (JSON keys match Python:
  `client_id`, `tenant`, `client_secret`, `certificate`, `use_cert_sn_issuer`,
  `client_assertion`), `BuildServicePrincipalEntry`, `(*ServicePrincipalEntry).Credential`,
  managed-identity `ParseManagedIdentityIDs`, `ManagedIdentityCredential`, and
  `TenantFromAccessToken` (unverified JWT `tid`).
- `pkg/azure/spstore.go` (phase 1): `ServicePrincipalStore` over
  `service_principal_entries-go.json` in the config dir: `Load(clientID, tenant)`,
  `Save(entry)` (replace by client+tenant), `Remove(clientID)`, `Clear()`. File 0600,
  dir 0700, written with an O_EXCL temp file and rename. Writes hold a lock file, like
  Python's `CrossPlatLock`, so parallel CI logins sharing a config dir keep all entries. The store path follows the Go-only-files PR's config dir helper.
- `internal/auth/login.go` (phase 2): flags, quick checks, SP and MI login paths, and
  subscription discovery in one tenant with the new credential.
- `pkg/azure/multicred.go` (phase 2): routing above.
- `internal/auth/logout.go`, `account clear` (phase 2): remove store entries.
- `docs/user-guide.md` (phase 2): login section.

### Python behaviours matched

- `-p` is the client secret only; a certificate needs `--certificate` (Python `main`).
- `--use-cert-sn-issuer` without `--service-principal` -> error.
- `--service-principal` without `--username` -> usage error text from `custom.py`.
- Missing secret/cert/token with `--service-principal`: prompt `Password: ` on a TTY
  and use the answer as the secret; with no TTY ->
  `Please specify both username and password in non-interactive mode.`
- No subscriptions -> `No subscriptions found for <appId>.` (SP);
  MI text from `login_with_managed_identity`.
- Invalid PEM -> `Invalid certificate, please use a valid PEM file. Error detail: ...`.

### Known differences

- With `--use-cert-sn-issuer`, `x5c` holds the certificate that matches the key, then
  any other certificates in the file (MSAL Go). Python sends only the first certificate.
- `--certificate` also accepts a password-less PKCS#12 file (azidentity
  `ParseCertificates`). Python accepts only PEM.

## Left to the builder

- Exact subscription discovery call for a single tenant (reuse
  `azure.DiscoverTenantSubscriptions`).
- `--allow-no-subscriptions` is out of scope unless the login-rework PR adds it; if it
  does, SP/MI honour it with Python's tenant-level account.
