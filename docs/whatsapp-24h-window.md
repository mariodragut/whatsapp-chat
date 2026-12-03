# The WhatsApp 24-hour customer service window

This is the part most likely to hurt when the demo meets real users. It explains the
rule, exactly where this procurement flow hits it, what it costs, what the demo does,
and what you should do for production. Facts marked "verify" change over time or are
reported inconsistently by sources. Where this document is unsure, it says so.

## 1. The rule

On the WhatsApp Business Platform (Cloud API) you cannot message a user freely.

- A **customer service window** opens (or is renewed) every time the user sends you a message. It lasts **24 hours from that user's last inbound message**.
- **Inside the window** you can send any message type: free-form text, interactive buttons, media, and also templates.
- **Outside the window** you can send **only approved message templates**. Anything else is rejected by the API.
- Only a message **from the user** reopens the window. Your own messages, a delivered or read receipt, or a template that you send do not. A user replying to a template (text or a quick-reply button tap) does open it.
- The window is **per user and per business number**. It is not per conversation topic.

What you see when you break the rule:

| Error | Meaning |
|---|---|
| `131047` | Re-engagement message: more than 24h since the user's last message, and you sent a non-template message |
| `131030` | Recipient not in the allowed list. Test-number only (see section 6) |

**`131047` usually arrives asynchronously.** The send call typically succeeds (HTTP 200
with a message id) and the failure comes later, in the webhook, as a status update with
`status: "failed"` and the code in `statuses[].errors`. Only sometimes is it returned
synchronously in the API response.

So the demo relies on **its own 24h clock** (the last inbound time it stored per user) to
decide between free-form, template and queue. Asynchronous failures from the webhook are
logged as `delivery_failed` events ("<recipient> <code> <title>") and shown on the
dashboard (`meta.WithStatusFunc`, wired in `cmd/server/main.go`); they do not re-queue the
message. The synchronous path, where the API itself answers `131047`
(`meta.IsWindowClosed`), is a fallback: the outbox then treats the window as closed even
if its clock says open. Your clock can drift from Meta's view (a message that arrived
while your server was down, a webhook you dropped), which is why production should act
on the asynchronous failures too (section 8).

## 2. Where this flow hits the trap

There are two windows, and the second one is easy to miss.

| Who | When their window is closed | Effect |
|---|---|---|
| **Accountant** | The accountant has not written to the bot in the last 24h. This is the normal case: accountants rarely message the bot, they only receive requests | The approval request (interactive buttons) **cannot be sent** as a free-form message. Without an approved template, the approval never arrives |
| **Requester (site manager)** | They asked at 9:00, the accountant approves the next day at 14:00. Their last inbound message is 29h old | The "approved, arrives in 5 days" ETA message cannot be sent. The user is silently left waiting |

The first case blocks the flow at the start. The second blocks it at the end and is more
dangerous because the system believes it succeeded: the request is approved in the database,
but the person who needs to know is never told.

Also note that interactive button messages are themselves free-form: they are only
allowed in the window. Outside it, buttons must come from a **template with quick-reply
buttons**.

## 3. Templates

A template is a message you define in advance (in WhatsApp Manager, or through the
Management API) and Meta reviews and approves. You send it by name, language and parameters.

### Categories

| Category | Use | Notes |
|---|---|---|
| Utility | Transactional messages about something the user did or is part of: order updates, approvals, account changes | The right category here. Must be non-promotional. Meta can reclassify a template it thinks is marketing |
| Marketing | Promotions, offers, re-engagement | Not appropriate. Most expensive |
| Authentication | One-time passcodes | Has special button rules. Relevant only if you add a PIN/OTP step |

### Approval

- Submit the template (name, language, category, body with `{{n}}` variables, optional buttons, example values for each variable).
- Review is usually minutes to hours, but can be longer or rejected. Do not plan a demo around approval landing "by tomorrow"; this is why the demo has the queue + nudge path.
- Rejections usually concern variables at the very start or end of the body, vague content, or content that looks promotional. Give concrete examples for every variable.
- Template names are lowercase letters, digits and underscores. A template is per language: `ro` and `en_US` are different templates with the same name.
- Verify the limits (body length, number of buttons, variable rules) in Meta's current template documentation before submitting. They have changed over time.

### Variables

`{{1}}`, `{{2}}`, ... are positional placeholders, filled at send time through the
`body` component parameters. Parameters cannot contain newlines or long runs of spaces and
have length limits (verify in the docs). Provide them in order.

### Buttons in templates

Templates can carry **quick-reply** buttons (and call-to-action buttons such as URL or phone).
A tap on a quick-reply button:

- opens a 24h window for the user (it is an inbound message);
- arrives in your webhook as a message of type **`button`** with `button.payload`, **not** as `interactive.button_reply`.

Free-form interactive messages (inside the window) are different: the tap arrives as
`interactive.button_reply.id`. This service handles both and maps them to the same
internal event (`internal/transport/meta/webhook.go`). If you implement your own webhook,
handle both shapes or taps on template buttons will be silently ignored.

**Payloads are set at send time.** The payload is not part of the approved template. At
approval time you only define the button label (`Aprob`, `Resping`). When sending, the
`button` component carries the payload per button:

```json
{
  "type": "button", "sub_type": "quick_reply", "index": "0",
  "parameters": [{ "type": "payload", "payload": "approve:12" }]
}
```

This is how a single approved template carries a different request id per message. The
demo sends `approve:<id>` and `reject:<id>` and the engine parses exactly those.

## 4. Template definitions to create

Create these in WhatsApp Manager > Message templates. Category **Utility**, language
**Romanian (`ro`)**. The body is user-facing, so it is in Romanian. Names must match
`TPL_APPROVAL` and `TPL_UPDATE`. `.env.example` ships both blank (queue + ping path);
the suggested names are `approval_request` and `request_update`.

### 4.1 Approval request (`approval_request`)

Body:

```
🛒 Cerere #{{5}} de la {{1}} (șantier {{4}}). Articol: {{3}}. Cantitate de cumpărat: {{2}}. Sunteți de acord?
```

The wording is deliberately neutral. A fixed sentence such as "trebuie cumpărate {{2}} {{3}}"
only agrees for some items and counts (Romanian needs "cumpărați" for "saci de ciment",
"cumpărată" for one item, and "30 **de** căști" from 20 up). Rendered example: "🛒 Cerere #12
de la Ion Popescu (șantier Pipera). Articol: căști. Cantitate de cumpărat: 15. Sunteți de acord?"

Parameters, in the order the engine sends them (`tplParams` in `internal/workflow/engine.go`):

| Variable | Value | Example for review |
|---|---|---|
| `{{1}}` | Requester name | Ion Popescu |
| `{{2}}` | Quantity to buy | 15 |
| `{{3}}` | Item (plural display name) | căști |
| `{{4}}` | Site | Pipera |
| `{{5}}` | Request id | 12 |

Buttons (quick reply): `Aprob`, `Resping`. At send time the demo sets payloads
`approve:{{id}}` (button index 0) and `reject:{{id}}` (index 1) where the id is `{{5}}`'s value.

Difference from the in-window message: the in-window version also says how many are in
stock ("(15 sunt pe stoc)"). The template has five parameters, so that sentence is
omitted. If you want it, add a sixth variable in both the template and the engine's `tplParams`.

Emoji at the start of a body is accepted, but if review rejects it, remove it.

### 4.2 Update (`request_update`)

Body:

```
Actualizare cerere: {{1}}
```

`{{1}}` is a free-text summary (the same text the engine would have sent in the window,
for example "✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile.").
No buttons.

Caveats for a one-variable "wrapper" template:

- Meta can reject bodies that are almost entirely a variable, as they look like a loophole for arbitrary content. Keep the fixed text around it substantial, and verify during review. If it is rejected, create one template per update kind (approved, rejected) with specific wording and fewer free variables.
- Newlines are not allowed inside parameter values. The summary should be one line.
- A wrapper template does not make arbitrary free-form messaging legal. Content must still match the utility category.

Both are created during the Meta browser setup session. If not approved in time, leave
`TPL_APPROVAL` and `TPL_UPDATE` empty and use the queue + ping path (section 7).

## 5. Pricing (state as of 2026-12, verify)

> **Verify on Meta's live pricing page before production.** The sources below disagree
> in places and pricing has changed several times. Treat the numbers here as a map of
> what to check, not as a quote.

What the sources reported at the time of writing:

- **Service messages (inside the 24h window).** Historically free. Reports indicate that from **2026-10-01** Meta bills messages sent inside the window, with about **1,000 free service messages per month per number** (verify the exact scope and counting rule).
- **Utility templates inside the window.** Free from 2025-07-01 until 2026-09-30, and **billed again since 2026-10-01** according to these sources.
- **Utility templates outside the window.** Billed per message, per recipient country. Rates are per market and published as a rate card.
- **Marketing templates.** Billed, at higher rates.
- Meta's own pricing page snapshot and third-party summaries **conflict** on some of these points (which message types count toward the free tier, and effective dates). That is why this document does not state per-message amounts.

For this demo the volume is a handful of messages and the bill is a non-issue. For production,
estimate: (requests per day) x (messages per request, in and out of window) x (country rate),
minus the free allowance. A flow with approvals that sit overnight will use out-of-window
templates for most accountant messages.

Sources:

- https://developers.facebook.com/documentation/business-messaging/whatsapp/pricing (Meta, primary)
- https://support.wati.io/en/articles/16954666-whatsapp-business-platform-api-pricing-changes-service-messages-and-click-to-message-ads
- https://sendpulse.com/blog/whatsapp-service-message-pricing
- https://support.twilio.com/hc/en-us/articles/53100480177819-Notice-Changes-to-WhatsApp-s-Pricing-October-2026
- https://developers.facebook.com/docs/whatsapp/cloud-api/get-started/ (setup and test number)

Prefer Meta's page over the vendor blogs. Vendors add their own markup and may lag behind.

## 6. Test-number limits

The free test number from API Setup is for development only.

- At most **5 recipient numbers**, each verified with a code sent over WhatsApp.
- Only the **`hello_world`** template is pre-approved. Custom templates need to be approved before they can be sent, and it is not guaranteed that the test number can use them (verify in your account; the demo is designed to work either way).
- Sending to a number not on the list fails with error **`131030`**.
- Sending a non-template message outside the window fails with **`131047`**.
- No business verification and a Meta-chosen display name. Not usable with real customers.

Consequences for the demo: the accountant and requester must both be among the 5 verified
numbers and both must have messaged the test number to open their windows. With `MODE=both`
you can keep one on a real phone and the rest in the simulator.

## 7. Workarounds, ranked

| # | Workaround | Verdict | Demo status |
|---|---|---|---|
| 1 | **Approved utility templates** (with quick-reply buttons for approvals) | The real fix. Deliverable any time, buttons keep working, taps reopen the window | Implemented when `TPL_APPROVAL` / `TPL_UPDATE` are set; needs template approval |
| 2 | **Queue + nudge** | Works without templates. The message waits until the user writes. Fine for a demo; bad if the user never writes | Implemented. The default when no template is configured |
| 3 | **Fallback channel** (email, SMS, web page with a signed approval link) | The robust answer for approvals that must not be missed. Out-of-band and independent of the window | Documented only |
| 4 | **Keep the window warm** (ask users to message the bot daily, or have the bot ask them to reply "ok") | Fragile. Depends on human habit, and a nudge itself needs a template | Documented only |
| 5 | **Click-to-WhatsApp ad / entry point windows** | Not applicable. Those give a longer free window after a user clicks an ad, and this flow has no ads. Not a way around the rule | Not applicable |
| 6 | **Unofficial clients** (whatsmeow, WhatsApp Web automation) | No. Violates the terms, risks banning the number, no support | Rejected |

### What the demo does (workaround 1 and 2)

The outbox (`internal/outbox/outbox.go`) decides per message:

1. Pick the sender by the user's `channel`.
2. Window open by the demo's own clock (last inbound within `WINDOW_HOURS`): send as is. If the API answers `131047` synchronously (the fallback path), treat as closed. If Meta reports it later in the webhook's `statuses[].errors`, the dashboard shows a `delivery_failed` event and the message is not retried.
3. Window closed and a template exists for this kind (`TPL_APPROVAL` for approvals, `TPL_UPDATE` for updates): send the template with the params and button payloads. Delivery = `template`.
4. Otherwise: store in the SQLite queue and send the `TPL_PING` template (`hello_world`, `en_US`) as a nudge, at most once per hour per number. Delivery = `queued`.
5. When the user next writes anything, `OnInbound` records the time and flushes the queue in order, re-checking each message.

State is visible in the dashboard (per-user window status, queue). The "⏩ +25h" control in the simulator lets you demonstrate it without waiting.

Known weaknesses of the demo path, worth knowing before you trust it:

- The ping text is the generic `hello_world`. The user gets an unexplained greeting and may ignore it.
- The ping is rate-limited to once per hour per number, in memory, so it resets on restart. A second run of the trap for the same number within an hour queues the message without a new ping.
- An asynchronous `131047` (or any failed status) is only logged as `delivery_failed`. The message is not queued again; the user has to write and the sender has to repeat the action.
- If the user never writes, the queued approval is never delivered. There is no expiry or escalation. Production needs both.
- The queue has no maximum age. A request approved weeks later would flush stale messages.

## 8. What changes for production

1. **Get templates approved** and set `TPL_APPROVAL` / `TPL_UPDATE`. This removes the dependence on the user writing first.
2. **Real number and business verification.** Lifts the 5-recipient limit, allows your own display name, and unlocks higher messaging limits.
3. **Decide delivery guarantees.** Approvals that matter should have a fallback channel (section 7, row 3) and an escalation when nobody answers.
4. **Add expiry and reminders.** Expire stale approval requests, remind accountants through a template, and tell the requester when something expires.
5. **Use delivery statuses.** The webhook delivers `statuses[]` (sent, delivered, read, failed). The demo logs failed ones as `delivery_failed` dashboard events. Production should tie each status to its message id, re-queue on `131047` and trigger the fallback.
6. **Watch the cost.** Count billed messages per request now that in-window messages are billed. Cut chatter (for example, avoid confirmation messages that add no information).
7. **Permanent token and monitoring.** Alert on `131047`, `131030` and token-expiry errors.
8. **Replace the dummies** (LLM, inventory) as described in the README.

## 9. Debug checklist

- Message "sent" but nothing arrives: check the dashboard for `delivery_failed` events (from webhook `statuses[].errors`) and the server log. `131047` means window closed. `131030` means the number is not on the test list.
- Buttons on a template do nothing: the tap arrives as type `button` with `button.payload`. Make sure the webhook parses it.
- Template rejected: check category, variable examples, and parameters at the start or end of the body.
- Works for you but not for the accountant: they never messaged the test number, or are not among the 5 verified recipients.
- Webhook never called: callback URL, verify token, and the `messages` subscription. Check the signature secret if you get 401s in the logs.
