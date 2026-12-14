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

## Registration (letting people sign themselves up)

By default nobody can create an account on their own: an administrator adds people, or they arrive through single
sign-on. To run OpenDuty as a hosted service where anyone can sign up, turn registration on:

- **At startup:** set `OPENDUTY_REGISTRATION=open` (anything else, or nothing, means closed). This is only the starting
  value.
- **In the app:** the people who run the installation see a **Registration** card under **My settings**. Switching it
  there is stored in the database and wins over the startup value, in both directions, until it is changed again. Those
  people are the **owners of the default organization**, which is the one created on first start (the account made from
  `OPENDUTY_ADMIN_EMAIL`). An ordinary organization owner, a responder, and any agent token cannot see or change it.

When it is on, the sign-in screen shows **Create an account** and `/app/register/` takes a name, an email address, a
password (8 to 200 characters) and an optional organization name. One transaction creates the person, a new organization
and their ownership of it, then signs them in. Each person gets an organization of their own: they cannot see or reach
anyone else's, and nobody else can see theirs. The email address is stored in lower case, and a second sign-up with an
address that exists (in any letter case) is refused without creating anything. Registration is off whenever password
sign-in is off (single sign-on only).

API: `POST /api/v1/auth/register` (`name`, `email`, `password`, optional `organization`) returns a session like sign-in
does; `GET`/`PUT /api/v1/instance/settings` (`registration_open`) is for the installation's administrators. Closed
registration answers `403` with code `registration_closed`. `GET /api/v1/auth/config` reports `registration`.

What it does not do yet, and what to do about it:

- **No email verification.** Anyone can sign up with any address, including one that is not theirs. If you open
  registration to the internet, put it behind something that checks (a captcha or an invitation step at your proxy) or
  accept that risk. Verification needs email delivery to be set up first.
- **A small limit per address.** Five sign-up attempts a minute from one network address, kept in memory in each server
  process. It sees the address that connects to OpenDuty: behind a reverse proxy that is the proxy, so everyone shares
  the limit; apply the real limit at the proxy.
- **New organizations start with no quotas.** Quotas are per organization and absent means unlimited, and nothing sets
  them at sign-up. Decide how to limit new organizations before you open registration to people you do not know.
- The older plain pages (`OPENDUTY_CLASSIC_UI=true`) have no sign-up form.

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
