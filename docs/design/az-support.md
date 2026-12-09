# az support: support tickets

Package: `internal/support`. User docs: [docs/user-guide.md](../user-guide.md#support-tickets-az-support). Original spec and plan: [spec](../superpowers/specs/2026-11-23-az-support-design.md), [plan](../superpowers/plans/2026-11-24-az-support.md).

## Purpose

Flag commands that match the Python `support` extension (names, required flags, enums).

## Layout

One flat package.

```
cobra cmd (commands.go)
  tickets / communication / files / ...
                    |
        createTicket, uploadFile, printFlat
                    |
                 Client (client.go)
        subscriptionClient   tenantClient
        (armsupport v2 clients, API 2024-04-01)
```

## Key pieces

| Piece | File | Role |
|---|---|---|
| `Client` | `client.go` | Interface over the armsupport clients, only the methods used. `subscriptionClient` and `tenantClient` (no-subscription) are the two implementations; fakes implement it in tests. |
| `Scope` | `scope.go` | Tenant ID plus optional subscription ID. `TenantLevel()` is true with no subscription. |
| `createTicket` | `tickets.go` | The create path for `tickets create`. |
| `objList`, `shorthand`, `strayArgs` | `tickets.go` | Python's list flags: aaz shorthand for `--secondary-consent` / `--quota-change-requests`, and space-separated values for `--contact-additional-emails` and `--require-24-by-7-response false`. |
| `printFlat` | `commands.go` | Prints output as aaz `client_flatten` does: `properties` fields at the top level, `systemData` only where the Python schema has it. |
| `readUpload`, `uploadFile` | `files.go` | Python's upload rules and chunking. |
| `list`, `pageToken` | `paging.go` | Shared list paging for `--max-items` / `--next-token`. |

## Create order

`createTicket` does what the Python extension's `TicketCreate` does:

1. Validate the problem classification ID and derive `serviceId` from it. Default the start time to now (UTC).
2. `CheckName` for the ticket.
3. Create the ticket. `fileWorkspaceName` is sent only when the user gave one. With `--no-wait` it returns once the request is accepted and prints nothing.

## Paging

`--next-token` uses Python's token, so tokens work in either CLI: base64 of `{"next_link": <URL of the page that was cut, or null for the first page>, "offset": <index in that page of the first item not shown>}`. `list` (`paging.go`) takes the first page of a query from the SDK pager and fetches every other page by link through an `arm.Client` pipeline built from the same credential and options, because the armsupport pagers cannot start from a link. When `--max-items` cuts the output it writes `WARNING: Token of next page: <token>` to stderr; a cut at the end of a page with a `nextLink` gives `{next_link: nextLink, offset: 0}` without fetching that page. As in Python, the token is used only with `--max-items`, and a first-page token (null `next_link`) needs the same `--filter` to resume. A token's `next_link` must be `https` on the ARM endpoint host and in normalized form, or it is rejected before any request carries the bearer token.

## Decisions

- **API errors are shown verbatim.**
