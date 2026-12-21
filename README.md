# Household Hub

Shared household finances and calendar. Bills with due dates, accounts, transactions, monthly budgets, and a family calendar for appointments and due dates. Everyone in the house has their own login. Reminders go out as in-app alerts, Windows notifications, browser pop-ups, phone push (ntfy), email, text message, or Discord/webhook.

One Go codebase, two versions:

| Version | What runs | Data |
|---|---|---|
| Unraid / Docker (amd64), Raspberry Pi (arm64) | `hhub serve` in a container (port 8080 inside, 8095 outside) | `/data/household.db` (appdata) |
| Windows | `HouseholdHub.exe` (window) + `hhub.exe background` (starts at sign-in) | Host mode: `%LOCALAPPDATA%\HouseholdHub\data\household.db`. Connect mode: on the Unraid server |

Windows modes (chosen on first start, changeable in Settings > My profile > Change server):
- **Connect**: the window shows the Unraid server; the background process shows Windows notifications for new alerts.
- **Host**: this PC is the server (127.0.0.1:8787, or 0.0.0.0 when "let phones use it" is ticked; Windows may ask to allow it through the firewall).

## Features

- Members with roles: admin (everything), adult (money + calendar), kid (calendar only). Any item can be private (only its owner sees it).
- Bills: one-time, daily, weekly, monthly, yearly, every N; month-end dates clamp (31st becomes Feb 28). Mark paid (optionally records the expense, and can move the next due date; later dates follow it), undo, autopay (marks itself paid on the due day), payment website link, assigned person.
- Money: accounts with running balance, transactions in/out, categories, CSV export.
- Budget: monthly budget per category with progress bars.
- Calendar: month grid and 60-day list, repeats, multi-day events, who it is for (colors per person), reminders (at start, 15 min ... 1 week, custom). Bill due dates appear on it. Private `.ics` feed per person for phone/Outlook calendars.
- Reminders: engine runs every minute, each reminder is sent exactly once (sent-log keyed by item, date, lead time and person), even across restarts. Overdue bill reminders the day after. Missed reminders up to 6 hours old (events) or 20 hours (bills) still go out after a restart.
- Notification channels per person: bell, Windows/browser pop-ups, ntfy, email (SMTP), SMS (Twilio or carrier email-to-text), webhook/Discord. Household-wide webhook for shared reminders.
- Statement import (Import page): CSV, OFX and QFX. PayPal activity CSV is recognised (only Completed rows; card deposits and bank transfers are marked as transfers). Other banks: columns are guessed and can be fixed in the preview; the mapping is remembered per account. Re-importing the same file adds nothing.
- Email reader (Settings > Email reader, admin): checks any number of IMAP mailboxes every 10 minutes, read-only (EXAMINE + BODY.PEEK, nothing marked read). Gmail, Yahoo, AOL and iCloud work with app passwords; Outlook.com no longer allows them, so forward its mail to a Gmail address. Rules (from/to/subject/body contains) decide what an email is and which account it belongs to; PayPal receipts and emails naming one of your bills are recognised even without a rule. New mailboxes start in preview mode. Anything unsure waits in Import > Email review. Bodies are never stored.
- Several folders per mailbox (Gmail labels too), picked from a list; a message in two folders is handled once.
- Statement folders (Settings > Auto import): CSV/OFX/QFX files saved into a folder are imported into its account every 10 minutes. Files are only read; each is imported once (by checksum). In Docker the folders live under `/statements` (map it to e.g. `/mnt/user/appdata/household-hub/statements`).
- No double counting: PayPal and bank transaction IDs are kept per account, and a charge seen by email, statement file, autopay or by hand within 3 days for the same amount is linked instead of added twice. Transfers between your own accounts are left out of income, spending and budgets.
- Bill matching: an imported or emailed charge whose payee matches a bill name ("STRAIGHTTALK*AIRTIME" for "Straight Talk") marks the closest unpaid due date paid and updates the bill amount when it changed. Bill emails with "amount due" update the next amount and notify the people the bill is for.
- Plan page: cash-flow forecast (bills, income schedules, found subscriptions), safe-to-spend and low-balance alerts; subscription finder with price-change alerts; daily automatic backups (data/backups, keeps 30, copies attachments).
- Phone alerts for bills carry a one-tap "Mark paid" button (ntfy; single-use link, needs the base URL set, works on the home network).
- Business page: business vs personal, Schedule C summary and CSV, category rules; receipts (photos/PDF) on transactions; split transactions; bulk edit.
- Reports: spending trends, net worth, year in review, savings goals, debt payoff (snowball vs avalanche).
- Family page: shared shopping and to-do lists, chores (kids tick, adults OK) with an allowance ledger, weekly meal plan that fills the shopping list.
- Documents: insurance cards, licenses, warranties with files and expiry reminders (adults only, private by default).
- Other calendars: read school/team/Google/Outlook .ics feeds into the family calendar (one-way, hourly).
- Wall display: read-only week view for a kitchen tablet via its own link (no sign-in, nothing private, no money).
- Security: two-step sign-in (authenticator app + backup codes), optional single sign-on for the admin (off by default), change log, trusted reverse proxy setting, outside-access guide.
- Assistant key (Settings > My notifications > Assistant access): one key per person for a helper such as JARVIS. It can only read a short summary (events today and tomorrow, unpaid bills due within 7 days, to-dos due by tomorrow; no balances) and add one-off private events with a reminder. Making a new key stops the old one.
- Backup download (admin).

## Security notes

Sign-in follows the AoN Sign-In Spec 2.1.0 (module vendored in `internal/signin`, shared test cases in `internal/signin/testdata/cases.json`).

- First login: a new install has no account and no password. The server prints a one-time setup code to its log at start (`First login: setup code XXXX-XXXX-XXXX-XXXX`). The first visitor needs that code, must be on this computer or the home network (not through a Cloudflare tunnel or an untrusted proxy), and chooses the admin password then. The admin's username is `AUTH_USERNAME` (default `aon0829`). Five wrong codes make a new code. The code is never shown on a web page.
- Forgotten admin password: run `hhub reset-password` on the server (Docker: `docker exec household-hub hhub reset-password`; Windows: `.\hhub.exe reset-password | Out-Host` in PowerShell in the install folder, so PowerShell waits for the output). It clears the first admin's password (the admin named `AUTH_USERNAME`, or else the oldest admin), turns off its two-step sign-in (removes the authenticator secret and backup codes), removes its single sign-on link and ends its sessions. Other members get a new password from an admin in Settings > Members. Within a minute the server log shows a new setup code; open the app and enter it with a new password. Nothing can reset a password over the web without signing in.
- Passwords: argon2id (m=19456 KiB, t=2, p=1). New passwords need 12 to 256 characters. Passwords saved by Household Hub 1.16 and older (bcrypt) still work and are re-saved as argon2id at the next sign-in. Note: after that, going back to 1.16 cannot read the new hash; back up `/data` before updating.
- Sessions: random 32-byte token in an HttpOnly, SameSite=Lax cookie, 30 days; only its SHA-256 is stored. The cookie is Secure over HTTPS (also behind a trusted proxy that sends `X-Forwarded-Proto: https`). Changing your password ends your other browser sign-ins.
- Cross-site requests: a browser write must come from this site: its `Origin` must match the address in the browser (over plain `http://` on the home network browsers send `Origin` but no `Sec-Fetch-Site`, and that is enough), and `Sec-Fetch-Site`, when sent, must say same-origin. Scripts that send neither must send JSON, `X-AoN-Request: 1` or `X-HHub: 1`. Requests with a bearer token skip this check. Pages that post send `Referrer-Policy: same-origin`; only the wall display (a read-only page that never posts) sends `no-referrer`, so its link does not leak.
- Two-step sign-in (Settings > Sign-in security): a 6-digit code from an authenticator app after the password. Each code works once. Turning it on shows 10 backup codes (`XXXX-XXXX-XXXX-XXXX`) once; each works once instead of a code, and the page shows how many are left. A new set (password plus a current code) replaces the old one. Turning it off needs the password and a code or a backup code; an admin can turn it off for a member who lost their phone (Settings > Members > Reset 2-step). It is refused, for the account and for an admin, while a single sign-on link stands ("Remove the single sign-on link first."): unlink first. After a right password the code page lasts 5 minutes and takes 5 wrong codes; the password step and each wrong code count toward the rate limit, which clears only after a right code. The authenticator secret is stored sealed (AES-256-GCM) with a key in its own file, `totp.key` in the data folder (`HHUB_KEY_FILE` to move it). The server opens (or makes) that file when it starts, and the log says so when it had to make a new one although sealed secrets exist. Keep that file with your backups: without it the codes stop working and members sign in with a backup code and set up their app again.
- Upgrading from 1.17 or older: two-step sign-in stays on. Secrets are sealed at the first start. The 8 older recovery codes (`XXXXX-XXXXX`) keep working until used, and members who have none of the new backup codes are sent to Settings > Sign-in security after each sign-in to make a new set.
- Rate limit: 10 failed sign-ins (or setup codes) per address and username in 15 minutes blocks that pair for the rest of the 15 minutes. Also, 50 failed sign-ins from one address in 15 minutes, over all usernames, block that address for every username (password spraying). **Behind a tunnel or reverse proxy, `TRUSTED_PROXIES` must be set** to the proxy's address: with it empty every visitor has the proxy's address, and 50 failures by anyone block sign-in for everyone for up to 15 minutes.
- Reverse proxies: forwarding headers (`X-Forwarded-For`, `Cf-Connecting-IP`, ...) count only from the addresses in `TRUSTED_PROXIES` (environment) or Settings > Security > Trusted proxy addresses; both lists are used. Without them, cloudflared on the same host is treated as an outside visitor, never as local. Keep the public `Host` header (no "HTTP Host Header" override in the tunnel), or every browser write gets 403.
- Windows notifiers use device tokens that can only read and acknowledge alerts and read the profile; revoke them in Settings > My notifications.
- Assistant keys reach only `GET /api/agent/brief` and `POST /api/agent/events`. Making one needs a browser sign-in plus the password again; its writes go to the change log. Any token kind other than a browser sign-in is refused everywhere else.
- SMTP/Twilio/ntfy secrets are typed into Settings > Household and never sent back to the browser.
- Browser pop-ups need https:// (or localhost). Over plain http on the LAN use ntfy or the Windows app.
- Not meant for the open internet without a reverse proxy with HTTPS.

## Single sign-on (optional, off by default)

An admin can link their own account to a single sign-on provider such as Authelia, and then sign in through it. It stays off until `OIDC_ISSUER`, `OIDC_CLIENT_ID` and `OIDC_REDIRECT_URL` are set: until then there is no button and the `/auth/oidc/...` addresses answer 404. The server log says `single sign-on is off` at start.

- Only an admin links, by hand: Settings > Sign-in security > Link single sign-on, with the password and a current authenticator code (not a backup code), in a sign-in made with the password. Two-step sign-in must be on. The browser goes to the provider and back; the link is made only for that admin. Unlink the same way (a demoted admin can still unlink). While the link stands, two-step sign-in cannot be turned off. `reset-password` removes both. The binding cookie of a sign-in under way is `hhub_oidc`.
- Single sign-on never makes an account, never makes anyone an admin and never matches an account by name or e-mail. Members other than linked admins keep signing in with their passwords.
- After a single sign-on the app still asks for its own code, unless `OIDC_PROVIDER_2FA` is on. Turn that on only when this app's client at the provider requires the provider's second factor (Authelia: `authorization_policy: two_factor`).

| Variable | Default | Meaning |
|---|---|---|
| `OIDC_ISSUER` | empty | The provider's address, for example `https://auth.example.com` (https only). |
| `OIDC_CLIENT_ID` | empty | This app's client id at the provider, for example `household-hub`. |
| `OIDC_CLIENT_SECRET` | empty | This app's client secret. Type it into the container settings yourself; never put it in a file in the repo. |
| `OIDC_REDIRECT_URL` | empty | `https://<this app's address>/auth/oidc/callback`, exactly as registered at the provider. |
| `OIDC_PROVIDER_2FA` | off | `on` skips this app's own code after a single sign-on (see above). |

Authelia client (one client for this app only; make the secret with `authelia crypto hash generate` and store only its hash in Authelia's configuration):

```yaml
identity_providers:
  oidc:
    clients:
      - client_id: household-hub
        client_name: Household Hub
        client_secret: '<the hash Authelia printed>'
        redirect_uris: ['https://<this app's address>/auth/oidc/callback']
        scopes: [openid, profile, email]
        token_endpoint_auth_method: client_secret_post
        pkce_challenge_method: S256
        authorization_policy: two_factor
```

Keep the provider's own address out of Cloudflare Access, or the server cannot read the provider's discovery document.

## Build

`.\build.ps1` = vet, tests, `hhub.exe`, `HouseholdHub.exe`, `dist\hhub-linux-amd64`, `dist\hhub-linux-arm64`.
`-Install` copies to `D:\AI Tools\Household Hub\`, makes Start Menu, Desktop and Startup shortcuts, starts the notifier.
`-Docker` builds `household-hub:dev` and recreates `household-hub-dev` on http://localhost:8095 (volume `household-hub-data`).
Icons: `python tools\make_icons.py`.

## Install

**Unraid:** add `https://github.com/aon082910/AoN-Unraid-Apps` under Apps, Settings, Template Repositories, then search for Household-Hub. Or import `unraid/household-hub.xml`.

**Docker (Unraid amd64 or Raspberry Pi arm64, 64-bit OS):**
```bash
docker run -d --name household-hub -p 8095:8080 -e TZ=America/New_York \
  -e AUTH_USERNAME=aon0829 -e TRUSTED_PROXIES= \
  -v /mnt/user/appdata/household-hub:/data allornothing/household-hub:latest
docker logs household-hub   # shows: First login: setup code XXXX-XXXX-XXXX-XXXX
```
Open `http://<server>:8095/` from the home network, enter the setup code and choose the admin password.

| Variable | Default | Meaning |
|---|---|---|
| `AUTH_USERNAME` | `aon0829` | Username of the first (admin) account, made at first login. On an install that already has users it only picks which admin `reset-password` clears (if an admin with that name exists; otherwise the oldest admin). |
| `TRUSTED_PROXIES` | empty | Reverse proxies whose forwarding headers are believed: IPs or ranges, comma separated (e.g. `172.18.0.5` for a proxy container). Leave empty only for direct access. Behind cloudflared or another tunnel or proxy it must be set (without it every visitor has the proxy's address, and 50 failed sign-ins from anyone block everyone for up to 15 minutes). Settings > Security has a second list; both count. |
| `TZ` | `America/New_York` | Reminders go out on this clock. |
| `HHUB_KEY_FILE` | `<data>/totp.key` | Key file for the sealed authenticator secrets. Made when the server starts, if it is not there. |

Single sign-on settings (`OIDC_*`) are in the Single sign-on section above.

**Raspberry Pi without Docker:** copy `dist/hhub-linux-arm64` to the Pi and run `HHUB_DATA=/home/pi/household-hub ./hhub-linux-arm64 serve` (a systemd unit with `Restart=always` keeps it running; the setup code is in `journalctl -u <unit>`).

**Windows:** build with `.\build.ps1 -Install`, then open Household Hub from the Start Menu. In host mode the setup code is in `%LOCALAPPDATA%\HouseholdHub\background.log`.

Image: [allornothing/household-hub](https://hub.docker.com/r/allornothing/household-hub) Â· MIT licensed.
