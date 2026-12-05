# AZ_SESSION: parallel sign-ins

## Purpose

`AZ_SESSION=<name>` gives each terminal its own profile and MSAL token cache, so
several terminals can stay signed in to different tenants or accounts, each with
its own default subscription, without overwriting each other.

## Difference from Python azure-cli

Python has no `AZ_SESSION`. Its nearest equivalent is `AZURE_CONFIG_DIR`, which
relocates the whole config directory (azure-cli-core `_environment.py:14`).
`AZ_SESSION` is narrower: it renames only this CLI's profile and token cache
inside the config directory, and it is carried into the kubeconfig written by
`az aks bastion` (see below); `az aks get-credentials` and
`az aks convert-kubeconfig` do not pin it. Python has nothing that pins its
config dir into a kubeconfig.

This CLI honours `AZURE_CONFIG_DIR` too (`config.Dir()` in `pkg/config/profile.go`),
and the two combine: session files go in `$AZURE_CONFIG_DIR`.

## How it works

Two places read the env var: `sessionFile` in `pkg/config/profile.go` derives
every file name from it, and `WriteKubeconfig` pins it into the kubeconfig.

```
AZ_SESSION=foo
   |
   +-- pkg/config/profile.go  GetConfigPath()  -> <dir>/azureProfile-go-foo.json
   +-- pkg/config/profile.go  MSALCachePath()  -> <dir>/msal_token_cache-go-foo.json
   |     used by GetSharedMSALCache() and the bastion AAD lookup in aad.go
   +-- pkg/config/profile.go  Delete()         -> removes the two files above (logout)

az aks bastion -> internal/aks/kubeconfig.go WriteKubeconfig()
   exec env: PATH=<exe dir>:$PATH, AZ_SESSION="foo"
   kubectl -> `az aks get-token` -> reads the same session files
```

| Piece | Location | Behaviour |
|-------|----------|-----------|
| Profile path | `pkg/config/profile.go` (`GetConfigPath`) | `azureProfile-go-<session>.json`, else `azureProfile-go.json` |
| Token cache | `pkg/config/profile.go` (`MSALCachePath`) | `msal_token_cache-go-<session>.json`, else `msal_token_cache-go.json` (`.bin`, DPAPI-encrypted, on Windows) |
| Logout | `pkg/config/profile.go` (`Delete`) | removes only the active session's profile and cache |
| Kubeconfig | `internal/aks/kubeconfig.go:73-80` (`WriteKubeconfig`) | adds `AZ_SESSION` to the exec env block when set |
| AAD bastion ssh | `internal/network/bastion/aad.go` | uses `MSALCachePath`; Python's cache only in azure-cli mode |

In the default MSAL sign-in mode, every credential-based command (`az pim`,
`az aks get-token`, `az aks bastion`, and so on) goes through the shared MSAL
cache or profile loader, so none needs session-specific code. The token-cache
part does not hold in azure-cli or Windows broker (WAM) mode; see the edge cases
below.

## Decisions

- **Env var, not a flag.** It must reach subprocesses (kubectl exec plugins,
  child shells) and every command without per-command plumbing.
- **Files in the config directory, not a new directory.** Keeps one config root.
  The `-go` names keep this CLI's files apart from the Python CLI's.
- **Pin into kubeconfig.** kubectl mints tokens by running `az` as a subprocess
  from whatever shell started it; without the pin it would read the default
  session's cache. The value is written with `%q`.
- **No fallback between sessions.** The AAD bastion lookup uses only the
  session's own cache. In azure-cli mode it reads the Python CLI's
  `msal_token_cache.json` instead, read-only.

## Edge cases and limitations

- Token-cache isolation applies to the default sign-in. With
  `az login --use-azure-cli`, tokens come from the Python CLI's single shared
  login, so only the profile and default subscription are per-session. With the
  Windows WAM broker, tokens are held by WAM; the per-session profile records
  which broker account to use, and no `msal_token_cache-go-<session>.json` is
  written.
- Only `az aks bastion` pins `AZ_SESSION` into a kubeconfig. `get-credentials`
  and `convert-kubeconfig` leave the exec env empty, so kubectl uses whatever
  `AZ_SESSION` the calling shell has. The bastion kubeconfig is a temp file
  deleted on exit unless `--kubeconfig <path>` is given.
- The session name is used verbatim as a file-name suffix. A name with `/` or
  `\` is rejected with an error.
- Unset or empty `AZ_SESSION` means the default files. A session never falls back
  to the default profile or token cache.
- Only profile and token cache are isolated. Other state in the config directory is
  shared.
- The kubeconfig pin freezes the session at write time. Changing `AZ_SESSION`
  later does not change an already-written kubeconfig.
- Local end-to-end testing of kubeconfig commands needs `--absolute-path`; see
  `.claude/rules/aks-kubeconfig-testing.md`.

## Tests

- `internal/aks/kubeconfig_test.go`: `AZ_SESSION` is pinned when set and absent
  when unset.
- `internal/devops/*_test.go` (`admin_test.go`, `repos/policy_test.go`,
  `pipelines/release_test.go`, `boards/query_test.go`): set `AZ_SESSION` only to
  point `profile.Load()` at a hermetic, nonexistent profile.
- `pkg/config/profile_test.go`: session file names, rejected separators,
  session migration, and `Delete`.

## See also

- User docs: [user guide](../user-guide.md#parallel-sign-ins-with-az_session),
  [pim.md](../pim.md) (multi-customer workflow).
