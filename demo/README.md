# Live demo: saas-demo.gofilament.elridhma.com

**Cloudly**, a sample SaaS company built with gofilament-saas, shown in the
Flutter admin app. One Go binary serves five panels (platform, customer,
agent, reseller and distributor) and the app that reads them.

## What it shows

The start page lists six demo seats. Every seat signs in with its email and the
password `demo`. The login screens have a one-click button for each.

| Seat | Panel | What it sees |
| --- | --- | --- |
| Priya Platform (`admin@cloudly.test`) | `/platform` | Runs Cloudly: plans, customers, invoices, partners and payouts |
| Omar Owner (`owner@northwind.test`) | `/app` | Northwind, a customer on the Starter plan that Cloudly bills directly |
| Chloe Client (`owner@bluebird.test`) | `/app` | Bluebird, a customer that the reseller StackShop bills and supports |
| Ari Agent (`ari@agents.test`) | `/agent` | An agent that earns commission on customers it refers |
| Rae Reseller (`rae@stackshop.test`) | `/reseller` | A reseller that sells, bills and supports its own customers |
| Dan Distributor (`dan@widewave.test`) | `/distributor` | A distributor with its own network of resellers |

The sample data is generated. It is the same on every reset, and its dates are
relative to the time of the reset. It has three plans, customers in every state,
the three kinds of partner with their history, a transfer waiting for the
customer's consent, a delegated-access grant, and a draft payout batch.

Flows to try:

- **Plans:** as Omar, upgrade Northwind from Starter to Team, see the prorated
  invoice and pay it with the test card.
- **Referrals:** as Ari, copy a referral link and open it in a private window.
  The start page has a "Try a sign-up" form. It takes a company name and a
  plan, creates the customer and pays the first month with the test card. Ari
  then sees the sign-up on the link and a new commission on hold. Without a
  referral link the form still works, and says that no partner was credited.
- **Payouts:** as Priya, send the draft payout batch. Ari's account has a
  payout that fails, and the other settles. Payout statuses are checked once a
  minute, so a payout shows as paid within a minute.
- **Payout setup:** as Dan, open Payout account: the row reads "Finish
  setting up". Its "Finish at the gateway" action opens a small page at
  `/demo/onboard` that stands in for the payment provider. Anyone can press
  "Complete setup", and the account shows as verified.
- **Reseller ordering:** as Rae, add a client and order a plan for it. The
  margin shows under My prices and in the wholesale charge Cloudly bills
  Rae.
- **Transfers:** as Omar, accept or decline the transfer Rae asked for.
- **Delegated access:** as Rae, open Bluebird's workspace from the customers
  list, work in it and leave.
- **Agreements:** as Priya, publish a new agent agreement. As Ari, accept it.
- **Distributor:** as Dan, open his reseller.

## Sandbox rules

| | |
| --- | --- |
| Accounts | Only the six demo sign-ins. "Try a sign-up" makes a customer record, not a login. There is no password reset |
| Data | In memory and shared between all visitors. What one visitor does, the next one sees, until the hourly reset |
| Reset | Every hour, on the hour (UTC), the data goes back to the same generated sample. `/demo/status` says how long is left |
| Money | None. The payment provider is a pretend one (golaravel's test driver) and nothing is charged or paid. Payouts use the same test driver |
| Sign-ups | "Try a sign-up" is capped at 50 per hour, and at 5 per hour from one address. Past either cap the form says so, and when it resets |
| Abuse limits | Per IP: 300 requests a minute, of which 40 may be writes. Bodies are capped at 1 MB |
| Mail | None. Nothing leaves the server: no mail, and "Verify domain" makes no DNS lookup |
| Uploads | Brand images go to a temporary folder that is wiped at the hourly reset |
| Search engines | `X-Robots-Tag: noindex` on everything |

## Running it locally

```bash
demo/client/fetch-admin.sh                          # clones gofilament at the go.mod version into demo/.gofilament
cd demo/client && flutter pub get && flutter build web --release && cd ../..
cp -r demo/client/build/web/. demo/flutterweb/      # the Go binary embeds this
go run ./demo                                       # http://localhost:8080
```

`go run ./demo` serves on `PORT` (default 8080). Without the Flutter build it
still starts. It serves the start page and the panel APIs, but the panels have
no app to open in. `go test ./demo` needs no Flutter build either.

## Deploying

[`.github/workflows/demo.yml`](../.github/workflows/demo.yml) runs when a
release is published, or by hand (*Demo, Run workflow*). It does three things:

1. Builds the Flutter web app, embeds it, and compiles a static Linux binary.
2. Uploads the binary to goplesk (`POST /api/v1/artifacts`).
3. Deploys it as the app `gofilament-saas-demo` (`POST /api/v1/apps/deploy`):
   200 MB of memory, `GOMEMLIMIT=170MiB`, health check on `/healthz`. The first
   run creates the app. Later runs swap the new version in blue/green after
   `/healthz` answers, so they need the port and the one after it free.

Before the first run:

1. **DNS:** add an `A` record for `saas-demo.gofilament` at the `elridhma.com`
   DNS host, pointing at the goplesk server.
2. **Secrets:** `GOPLESK_CLUSTER_KEY`, and `GOLARAVEL_READ_TOKEN` (used only
   when the module repositories are private).
3. **Variable `DEMO_PORT`:** a free port pair. It has no default, and the job
   fails at once without it. Do not use 8095/8096 or 8098/8099, which other
   apps on the server use.
Optional variables: `DEMO_DOMAIN`, `DEMO_APP` and `GOPLESK_URL`.

The pretend payment provider's links need the demo's public address. The
workflow builds `https://$DEMO_DOMAIN` into the binary. The environment
variable `DEMO_BASE_URL` overrides it when set. Without either, links point at
`http://localhost:8080`.
