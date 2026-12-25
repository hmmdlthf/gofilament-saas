# AI connector tools

gofilament-saas gives AI apps connected to a panel (gofilament `Panel.MCP`, golaravel `pkg/mcp`) read-only tools
over what its billing screens show. Nothing here changes data: plan changes, invoices marked paid and access stay
in the panels.

```go
admin.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.AdminTools(billing)}})
app.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.CustomerTools(billing, customerOpts)}})
```

Pass the same `CustomerOptions` the screens got. Partner programs bring their own tools:
[gofilament-affiliates](https://github.com/hmmdlthf/gofilament-affiliates/blob/main/docs/partner-ai-tools.md).

## Tools

| Provider | Tool | Returns |
|---|---|---|
| `AdminTools` | `workspaces_list` | workspaces (billing customers): plan, subscription status, credit; `search`, paging |
| | `workspaces_get` | one workspace: subscription (price, status, next renewal, scheduled change, payment problems), latest 5 invoices |
| | `plans_list` | plans with prices, trial, features, visibility; `include_archived` |
| | `subscriptions_list` | subscriptions; `status`, `search`, paging |
| | `invoices_list` | subscription invoices, newest first; `status`, `workspace`, paging |
| | `revenue_summary` | the dashboard: MRR per currency, subscriptions by status, new and churned in 30 days |
| `CustomerTools` | `billing_status` | the workspace's subscription and what its open invoices still ask for |
| | `billing_invoices_list` | the workspace's subscription invoices (named so it doesn't clash with an app's own `invoices_list`) |

Lists take `limit` (1–50, default 20) and `cursor` and return `{items, next_cursor, total}`. Money is a decimal
string next to its currency.

## Permissions

Every tool names a permission and an area, so gofilament's AI permissions (role AI read, workspace switches,
connection areas) apply:

- `ToolOptions.Ability` is the permission of every tool in the set; default each tool's screen permission
  (`customers.viewAny`, `plans.viewAny`, `subscriptions.viewAny`, `invoices.viewAny`, `billing.viewAny`,
  `billing-invoices.viewAny`). Apps with their own permissions pass theirs (gopos: `platform.manage`,
  `billing.view`).
- `ToolOptions.Group` is the area; default the screens' menu group (`Group`, `CustomerOptions.NavigationGroup`).

## Privacy

Tools leave out contact details (email, address, phone), tax ids, saved cards and signed pay, card and
delegation links: what an AI reads leaves the system.
