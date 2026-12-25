# Referrals

The `referrals` package rewards customers who bring new customers. Each customer has a code and a link to share. A new
customer gets a welcome reward, and the one who referred it gets a reward once the newcomer has really paid.

It is for ordinary customers. People and companies who sell for a commission belong to
[gofilament-affiliates](https://github.com/hmmdlthf/gofilament-affiliates).

## How a referral goes

| Status | When | What happens |
| --- | --- | --- |
| `joined` | the newcomer signs up | its reward is given, if the kind allows that upfront |
| `coming` | it pays a subscription invoice with real money | the other rewards wait `HoldDays` |
| `rewarded` | the wait is over and the invoice is still paid | the referrer's reward is given |
| `refused` | staff refuse it, or a partner takes the customer over | nothing more is given |

- A full refund during the wait (a credit note, or a refund at the gateway) takes it back to `joined`. The next invoice
  the newcomer pays starts the wait again.
- An invoice that credit covered whole isn't a payment.
- What is promised at sign-up is kept, whatever changes in the settings later.
- Failed rewards are tried again after an hour. A reward has a key, so it is given once.

## Who can refer whom

- Not yourself: the same account or the same mailbox is refused (dots and `+tags` don't help).
- Two addresses at the same company domain wait for staff (`Referral.Review`). So do rewards above `YearLimit`.
- One referrer for each newcomer.
- `Options.Eligible` leaves accounts out. **Leave out customers a partner bills or prices**: credit on their invoices
  comes out of the partner's margin.

## Set it up

```go
store, _ := referrals.NewSQLStore(db, database.Postgres, "platform_") // store.Migrate, or your own migration
refer, err := referrals.New(referrals.Options{
    Store: store, Billing: billing, Events: dispatcher, // the dispatcher billing uses
    BaseURL: "https://example.com", Landing: "https://example.com/signup",
    Kinds: []referrals.Kind{referrals.BillCredit(billing), referrals.AICredits(meter)},
    Defaults: referrals.Settings{HoldDays: 14, LinkDays: 60, YearLimit: 12,
        Referrer: referrals.Reward{Kind: referrals.KindBillCredit, Amounts: map[string]int64{"LKR": 150000}},
        Friend:   referrals.Reward{Kind: referrals.KindBillCredit, Amounts: map[string]int64{"LKR": 100000}}},
})
refer.Routes(app)            // GET /i/CODE remembers the code and goes to Landing
go every5Minutes(refer.RunDue)
```

The program is off until `Settings.Enabled`.

At sign-up:

```go
click, ok := refer.From(r)                                  // the link that was opened, if any
invite, err := refer.Invitation(ctx, click.Code, "LKR")     // who invites, and the reward, for the form
_, err = refer.Join(ctx, referrals.JoinRequest{Friend: tenantID, Code: click.Code, ClickedAt: click.At, Email: email})
```

Call `Join` once the tenant has its billing customer. Set `NoFriendReward` when it signed up with an offer that doesn't
combine with a referral. If the app has partner links too, let the link opened last win, so nobody pays twice for one
customer, and pass `Options.CodeTaken` to keep the codes apart.

Events for emails: `referrals.joined`, `referrals.coming`, `referrals.given`, `referrals.review`, `referrals.refused`.

## Rewards

`BillCredit` takes money off the next subscription invoices (`Billing.AddCredit`, see [billing](billing.md)). `AICredits`
adds AI credits. An app adds a kind with `Kind{Key, Label, Money, Upfront, Text, Give}`; `Give` must give nothing for a
key it has seen. Set `Upfront` only for rewards that are worth nothing until the newcomer pays.

## Screens

```go
shop.Page(panels.Refer(refer, panels.ReferOptions{Newcomer: "shop", Newcomers: "shops"}))
panels.Referrals(central, refer, panels.ReferralsOptions{Currencies: []string{"LKR"}})
```

- **Refer a friend** is a Flutter page: the app draws the page `refer` from `GET <panel>/api/refer`
  (`panels.ReferState`): the link with its QR code, a WhatsApp link, the rewards, and how far each newcomer is.
- **Referrals** lists them all for staff, with Approve, Refuse and Stop this code. The menu shows how many wait.
- **Referral rewards** switches the program on and sets the rewards and rules.
