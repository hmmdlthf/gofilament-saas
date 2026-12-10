# AI connector tools

gofilament-saas gives AI apps connected to a panel (gofilament `Panel.MCP`, golaravel `pkg/mcp`) read-only tools
over what its billing and partner screens show. Nothing here changes data: plan changes, payouts, invoices
marked paid and access stay in the panels.

```go
admin.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.AdminTools(billing)}})
app.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.CustomerTools(billing, customerOpts)}})
reseller.MCP(filament.MCPOptions{...,
	Providers: []mcp.Provider{panels.ResellerTools(pm, agentOpts)},
	Delegate:  panels.ResellerDelegate(app, pm, agentOpts), // app has panels.DelegatedAccess
})
distributor.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.DistributorTools(pm, agentOpts)}})
agent.MCP(filament.MCPOptions{..., Providers: []mcp.Provider{panels.AgentTools(pm, agentOpts)}})
```

Pass the same options the screens got (`CustomerOptions`, `AgentOptions`).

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
| `ResellerTools` | `customers_list`, `customers_get` | the reseller's customers: plan, status, next renewal, its access to their workspace |
| | `commissions_list`, `payouts_list` | earnings and payouts (resellers the platform pays, as their screens) |
| | `statements_list` | monthly statements (resellers a partner bills, as their Bills screen); `status`, paging |
| `ResellerDelegate` | `clients_list`, `client_<tool>` | client workspaces with active access, and their panel's tools (gofilament `MCPDelegate`) |
| `DistributorTools` | `resellers_list`, `resellers_get` | the distributor's resellers: tier, status, billing, customers |
| | `statements_list` | statements the distributor got, or with `issued` the ones it sent its resellers; `status`, paging |
| `AgentTools` | `referrals_list` | referred customers, with only what the partner may see |
| | `commissions_summary` | balances (owed, on hold, in transit), customers, tier, next tier's criteria |
| | `commissions_list`, `payouts_list` | the agent's commissions (`status`, `search`) and payouts, as its screens |

Lists take `limit` (1–50, default 20) and `cursor` and return `{items, next_cursor, total}`. Money is a decimal
string next to its currency.

## Permissions

Every tool names a permission and an area, so gofilament's AI permissions (role AI read, workspace switches,
connection areas) apply:

- `ToolOptions.Ability` is the permission of every tool in the set; default each tool's screen permission
  (`customers.viewAny`, `plans.viewAny`, `subscriptions.viewAny`, `invoices.viewAny`, `billing.viewAny`,
  `billing-invoices.viewAny`, `partner-customers.viewAny`, `partner-commissions.viewAny`, `partner-payouts.viewAny`,
  `my-resellers.viewAny`, `referred-customers.viewAny`, `partner-statements.viewAny`). Apps with their own permissions pass theirs
  (gopos: `platform.manage`, `billing.view`).
- `ToolOptions.Group` is the area; default the screens' menu group (`Group`, `CustomerOptions.NavigationGroup`,
  `AgentOptions.NavigationGroup`).
- Partner tools also check that the request's organisation is a partner of the right kind.

## Privacy

Tools leave out contact details (email, address, phone), tax ids, saved cards and signed pay, card and
delegation links: what an AI reads leaves the system.

## Client workspaces

`ResellerDelegate` fills `filament.MCPDelegate.Grants` with `partners.Manager.Delegations`: the reseller's active,
unexpired grants whose customer it still looks after (what `VerifyDelegation` accepts), for the signed-in partner
user. Calls run in the customers' panel as the delegate with the grant's role and refused screens; an ended grant
removes the tools on the next call. Apps that resolve the workspace by host set `Prepare` on the result.
