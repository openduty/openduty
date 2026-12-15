# Authentication: two-factor and single sign-on

OpenDuty signs people in with a password, and can add two things on top:

- **Two-factor** (TOTP) for password logins, with recovery codes.
- **Single sign-on** through any OpenID Connect (OIDC) provider.

Both are optional and off until you configure them.

## Where people sign in

The web app at `/app/` is the sign-in and the interface. The bare address (`/`) and the older addresses
(`/login`, `/agents`, `/incidents/<id>`, which emailed and chat links may still point at) redirect to the same place in
the app, and a `next` link is kept when it is a path on this site. Nothing else from the address is carried over.
Redirects are relative, so they work behind a reverse proxy and on any host name. Custom status-page domains are not
affected: they are answered before any of this.

The older server-rendered pages, which need no JavaScript, are an explicit fallback: set `OPENDUTY_CLASSIC_UI=true` to
serve them at `/login` and `/`. A binary built without the front-end (a plain `go build` in a fresh checkout) serves
them automatically, since there is no app to send people to. They are the older screens: they do not follow the app in
every detail, so use them only if you need that.

## Inviting a teammate

Owners and administrators can open **Team**, enter an email address, select
viewer, responder or admin, and choose **Create invite link**. Share it privately
with the intended recipient. It works with registration closed and without SMTP.
Alternatively, **Email invitation** queues a private link for delivery. Configure
SMTP, the public base URL and the same stable `OPENDUTY_SIGNING_SECRET` on core
and notify. Check delivery status or revoke pending invitations under **Team**.
For API clients, send `{"email":"new@example.org","role":"responder","send_email":true}`
to `POST /api/v1/members/invites`, list with GET on that path, and revoke with
`DELETE /api/v1/member-invites/{id}`. Omitting `send_email` returns the link instead.
A link works once for 48 hours. Issuing another for the same address in this
organization replaces it. The issuer must still be an owner or admin at redemption.

New users enter their name and password. Existing users sign in as the invited
address, reopen the link and select **Use my signed-in account**. Their existing
password, second factor and other memberships are unchanged. An invitation
cannot promote an existing member. Use the role selector for that.

## Sessions and password recovery

The styled app and installed PWA use a persistent HttpOnly, SameSite=Lax
cookie with the server session lifetime (seven days by default). Serve over
HTTPS. Secure is relaxed only for local HTTP loopback development. Browser
requests send `X-OpenDuty-Web: 1` and the API checks cross-origin requests.
Programmatic clients should continue to omit that header and use bearer tokens.
Each tab keeps its organization. After a restart the app remembers the last
organization ID and verifies membership again. A push link selects the incident's
organization. No authentication token is saved in browser storage.
After upgrading from tab storage, sign in once to establish the new cookie.

**My settings → Change password** requires the current password. **Forgot your
password?** on the login screen queues a link through the notify worker. Set
`OPENDUTY_BASE_URL` on both services and configure [email](notifications.md).
The response is the same for unknown addresses. Links expire 30 minutes after
issue and a later delivery replaces the earlier link. Changing or resetting a
password revokes sessions and outstanding password challenges. Two-factor
authentication stays enabled.

For a local password account without email delivery, run the following with
the app database URL set. Read the new password from a private file or pipe.
The command reads the first line from standard input.

```sh
openduty auth reset-password engineer@example.com < /secure/new-password
```

## Registration (letting people sign themselves up)

By default nobody can create an account on their own: an administrator adds people, or they arrive through single
sign-on. To run OpenDuty as a hosted service where anyone can sign up, turn registration on:

- **At startup:** set `OPENDUTY_REGISTRATION=open` (anything else, or nothing, means closed). This is only the starting
  value.
- **In the app:** the installation's administrators see a **Registration** card under **My settings**. Switching it
  there is stored in the database and wins over the startup value, in both directions, until it is changed again. An
  ordinary organization owner, a responder, and any agent token cannot see or change it. Who the administrators are is
  described under [Administrators](#administrators-of-the-installation).

When it is on, the sign-in screen shows **Create an account** and `/app/register/` takes a name, an email address, a
password (8 to 200 characters) and an optional organization name. One transaction creates the person, a new organization
and their ownership of it, gives that organization the default limits (below), then signs them in. Each person gets an
organization of their own: they cannot see or reach anyone else's, and nobody else can see theirs. The email address is
stored in lower case, and a second sign-up with an address that exists (in any letter case) is refused without creating
anything. Registration is off whenever password sign-in is off (single sign-on only).

API: `POST /api/v1/auth/register` (`name`, `email`, `password`, optional `organization`, optional `captcha_token`)
returns a session like sign-in does, or `202` when the address has to be confirmed first (below).
`GET`/`PUT /api/v1/instance/settings` is for the installation's administrators. Closed registration answers `403` with
code `registration_closed`. `GET /api/v1/auth/config` reports `registration`, `registration_requires_verification` and,
when a captcha is configured, `captcha` with its `site_key`.

Before you open registration to people you do not know, turn on **email confirmation**, set **limits for new
organizations**, and set `OPENDUTY_TRUST_PROXY_HEADERS=true` if a reverse proxy is in front. Each is below.

### Email confirmation

With **New accounts must confirm their email address** on (a switch in the Registration card, or
`OPENDUTY_REGISTRATION_VERIFY_EMAIL=true` as the startup value), registering creates the account but signs nobody in.
The person gets a message with a link; opening it shows a button, and pressing the button confirms the address. Until
then **no way of signing in works**: not the password, not two-factor, not single sign-on, because the database
refuses to start a session for an account that is waiting. A wrong password still answers "invalid credentials", and the
"address not confirmed" answer comes only after the password is right, so it cannot be used to find out which addresses
have accounts.

- **It needs email to work.** The link is sent by the delivery worker (`openduty-notify`) over the same email
  channel as pages, so SMTP must be set up (see [notifications](notifications.md)) and `OPENDUTY_SIGNING_SECRET` must
  be set on **both** core and notify. Without the secret the switch cannot be turned on (`signing_secret_missing`), and a
  startup default that asks for it answers sign-up with `verification_unavailable` instead of creating an account nobody
  could finish. With the secret but no working mail, people can register but never confirm: **register a test account
  before you rely on it.**
- The link is signed, never expires, and can only confirm that one account. A link from a status page subscription
  cannot confirm an account, and the reverse. Opening a link twice is harmless.
- A person who lost the message can ask for it again from the register or sign-in screen
  (`POST /api/v1/auth/verify/resend`). The answer is the same whether or not the address is waiting, and it is limited
  to three messages per address a day, so one address cannot be mail-bombed.
- Accounts that already exist, invited people, and single sign-on accounts are not affected. Only accounts that
  registered themselves while this was on are held back.

### Limits on sign-up

Sign-up attempts are counted **in the database**, so every server process shares one count and a restart does not
reset it: five a minute and forty a day from one client address. Sign-up, resending, and confirming each have their own
limit (`429` with `Retry-After`). Only a keyed hash of the client address (or email address) is stored, never the value,
and rows older than a day are deleted as new ones arrive.

Which address is "the client" matters behind a reverse proxy, where every connection comes from the proxy. Set
`OPENDUTY_TRUST_PROXY_HEADERS=true` **only** when a proxy you control sets `X-Forwarded-For`: the **last** entry of that
header is used, which is the one your proxy added, so a client cannot choose its own address by sending the header
itself. Without it the header is ignored. IPv6 clients are counted by `/64`. This is the same rule the status page
subscription form uses.

### Limits for new organizations (quotas)

The operator sets default limits in the Registration card (or `PUT /api/v1/instance/settings` with
`default_quotas`): the number of **services**, **checks** and **people** a new organization may have. Empty means no
limit. Each new organization gets a copy when it is created, and organizations that already exist are never changed.

The limits are enforced where the rows are written, in the database, so the API, an import and a provider cannot skip
them. A request over a limit answers `403` with code `quota_exceeded`. A limit set below what an organization already
has stops it adding more and removes nothing. Per-organization limits are set by an administrator with
`PUT /api/v1/instance/orgs/{id}/quota` (`{"services": 20, "checks": null}`: a number sets it, `null` removes it) and read
with `GET` on the same path. An organization's own people can see that they hit a limit but cannot change it. Only
services, checks and people are limited. Status pages, agents, hosted checks (which have their own fixed caps) and
everything else are not.

### Blocking email domains, and a captcha

Optional, for people who do not want throwaway addresses or bots:

- **Blocked domains.** A list in the Registration card (or `blocked_domains` in the settings API), plus
  `OPENDUTY_REGISTRATION_BLOCKED_DOMAINS` (comma or space separated) from the server. A domain also blocks its
  subdomains. Sign-up from one answers `400` with code `email_domain_blocked`. There is no built-in list of
  disposable-mail services: such lists go out of date, so you supply yours.
- **Captcha.** Set `OPENDUTY_REGISTRATION_CAPTCHA_VERIFY_URL` and `OPENDUTY_REGISTRATION_CAPTCHA_SECRET` (and
  `OPENDUTY_REGISTRATION_CAPTCHA_SITE_KEY` for clients) and sign-up must carry a `captcha_token` the service accepts. It
  speaks the verification call that Cloudflare Turnstile, hCaptcha and reCAPTCHA share (the secret and the token posted
  as a form, `{"success": true}` back). The URL must be `https` (`http` only for localhost). If the service is down,
  nobody can register (`503`, `captcha_unavailable`): an outage does not switch the check off. **This is the server
  side only.** The sign-up page in the app does not draw a widget; the site key is in `/api/v1/auth/config` for a front
  end that does, or put the check at your proxy.

### Administrators of the installation

The people who run the installation are **named**, not inferred. Each is a person with an account, listed under
**Administrators** in the Registration area, or with `GET`/`PUT /api/v1/instance/admins` (`{"email": "...", "admin":
true}`). They need not belong to any organization. The first owner made from `OPENDUTY_ADMIN_EMAIL` is one. On an
installation upgraded from before this existed, everyone who owned the organization called `default` was made an
administrator once, and nothing depends on that organization afterwards. The last administrator cannot be removed
(`409`, `last_admin`), so the installation cannot be left with nobody who can change these settings.

### On the older plain pages

The older pages (`OPENDUTY_CLASSIC_UI=true`) have no sign-up form of their own. When registration is open their sign-in
page links to **Create an account** in the app, and says to confirm the address first when that is why a sign-in was
refused.

### What has and has not been tested

Tested against a real database: the confirmation flow and the refusal on every path that starts a session, the shared and
proxy-aware limit (including a second server process), the blocklist, the captcha hook against a local stand-in service,
administrators and the last-administrator rule, default and per-organization quotas on services, checks and people, the
delivery message (address and link read at send time, never stored on the queue), and the new screens in a browser.
**Not tested:** delivery through a real mail server, a real captcha service, or many servers behind a real proxy and
load balancer. The confirmation email is only as reliable as your SMTP.

## Two-factor

Needs `OPENDUTY_SIGNING_SECRET` on the core server. Authenticator seeds are stored encrypted with a key derived from it. Without the secret, the Settings card says two-factor is not available.

People turn it on themselves under **Settings → Two-factor authentication**: add the key to an authenticator app, type the code it shows, and save the ten recovery codes (shown once, each works once).

After that, a correct password only starts a five-minute challenge; a session is issued only once a code (or a recovery code) is accepted.

Things worth knowing:

- A code works once. Five wrong codes lock second-step attempts for that person for 15 minutes. Someone who knows a password can therefore lock that person out for a short while.
- Changing `OPENDUTY_SIGNING_SECRET` makes stored authenticator seeds unreadable. Recovery codes keep working, and people can set up again afterwards.
- Single sign-on logins do not ask for an app code: the identity provider is responsible for that.
- There is no org-wide "require two-factor" setting.

### Getting someone back in

- An owner or administrator can reset a member's two-factor on the **Team** page (or `DELETE /api/v1/members/{id}/two-factor`). This is refused for people who belong to more than one organization, since it would change their sign-in elsewhere.
- Break glass, on the server: `OPENDUTY_DATABASE_URL=… openduty auth reset-2fa person@example.com`.

## Single sign-on (OIDC)

Set on the core server:

| Variable | Meaning |
|---|---|
| `OPENDUTY_OIDC_ISSUER_URL` | The provider's issuer URL (it must serve `/.well-known/openid-configuration`). Setting it turns SSO on. |
| `OPENDUTY_OIDC_CLIENT_ID`, `OPENDUTY_OIDC_CLIENT_SECRET` | From your provider. |
| `OPENDUTY_OIDC_SCOPES` | Extra scopes, space or comma separated (`openid`, `email` and `profile` are always requested). |
| `OPENDUTY_OIDC_LABEL` | Button text. Default "Sign in with SSO". |
| `OPENDUTY_OIDC_ALLOWED_DOMAINS` | Comma-separated email domains allowed to sign in (exact match). Empty means any. |
| `OPENDUTY_OIDC_AUTO_CREATE` | `true` creates an account on first sign-in. Single-organization installs only. |
| `OPENDUTY_OIDC_DEFAULT_ROLE` | Role for created accounts: `admin`, `responder` or `viewer` (default `viewer`). Never `owner`. |
| `OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL` | Accept emails the provider does not mark verified. Off by default. |
| `OPENDUTY_PASSWORD_LOGIN` | `false` hides and refuses password sign-in. Needs SSO configured. |

Register the redirect URI `OPENDUTY_BASE_URL` + `/api/v1/auth/oidc/callback` with the provider. The server uses the authorization-code flow with PKCE, a state and a nonce, and verifies the ID token's signature, issuer, audience and expiry. Only asymmetric signing algorithms are accepted.

How a sign-in is matched:

1. A person already linked to the provider's subject id signs in.
2. Otherwise, the provider's **verified** email is matched to an existing account once, and the subject is remembered from then on.
3. Otherwise an account is created only if `OPENDUTY_OIDC_AUTO_CREATE=true`.

Some providers (Azure AD among them) omit `email_verified`; you may need `OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL=true` for those, and should only do that when the provider controls who can claim an address.

### Limits

- One provider per installation, not per organization.
- No group or role mapping: roles are set on the Team page, or by the default role above.
- Turning password login off removes the normal way in if the provider is down. Keep `openduty auth reset-2fa` and database access in mind, and test SSO before disabling passwords.
