<p align="center">
  <img src="./caddymgmdev/cmd/server/web/CaddyMGM.png" alt="CaddyMGM" width="220" />
</p>

# caddymgm

<p align="center">Management web interface for Caddy web hosts.</p>

## Overview

CaddyMGM gives you a web UI to:

- view all managed web hosts
- create and edit reverse proxies or static file hosts
- manage ACME authorities
- inspect website logs
- map website accesses by GeoLite2 location and client IP
- manage CaddyMGM authentication and web interface settings
- protect individual web hosts through one central OIDC provider
- provide scoped MCP access for AI agents, including reports and controlled configuration changes

The Caddy configuration stays outside the container.
Caddy can run separately and can be updated independently from CaddyMGM.

## AI Development Transparency

CaddyMGM is developed with the assistance of **OpenAI Codex**, an AI coding agent, under the direction of the project maintainer.

## Current Capabilities

### Web hosts and certificates

- Create, edit, enable, disable, and delete reverse-proxy and static-file web hosts.
- Manage each host's visibility, upstream transport TLS, authentication, request-body limit, allowed methods, blocked paths, managed request/response headers, response compression, security-header profile, and TLS protocol range.
- Keep TLS disabled for newly created hosts until it is explicitly enabled and an ACME authority is selected.
- Manage built-in and custom ACME authorities, private Root CAs, issued-certificate expiry information, and locally managed certificate files.
- Deleting a web host also removes its managed access log and locally managed certificate files.

### Web protection and client IP handling

- Apply global country allow/block policies, manual allow/deny IP or CIDR lists, and external HTTPS blocklists.
- Preserve comments in manual IP lists and accept DNS names in both manual allow and deny lists. A and AAAA addresses are resolved when saved and refreshed every 12 hours.
- Refresh external blocklists every 24 hours without replacing a configuration that is already waiting to be applied. Duplicate public IP/CIDR entries are deduplicated.
- Select the visitor-IP source: direct remote IP, `X-Forwarded-For`, or `X-Real-IP`. Header-based sources require trusted proxy CIDRs to prevent spoofed client addresses.
- Control how `X-Forwarded-For` is passed upstream: append, replace with the visitor IP, or remove it.

### Dashboard, logs, and staged Caddy changes

- Inspect web-host status, access-log activity, security statistics, blocked IPs, current protection rules, and GeoLite2-backed access locations.
- Filter Dashboard security statistics by web host and time period. Trend charts include an interactive crosshair and the timestamp for the hovered point.
- View realtime Caddy service logs, per-host access logs, and OIDC authentication events.
- Save Caddy-affecting changes as pending changes, review their summary from the top-right action, and apply all of them together when ready. CaddyMGM-only settings such as log retention and MCP token administration take effect immediately and do not reload Caddy.

## MCP Integration

CaddyMGM includes a token-protected Model Context Protocol endpoint at `POST /mcp`. Configure it under **Settings -> MCP Integration**. Generate a separate token for every agent or integration and copy the token when it is shown: token values are displayed only once and are stored only as hashes.

Each token can be granted only the scopes it needs. Existing tokens can be renamed and their permissions edited at any time without changing the token value, ID, usage history, or creation date. Changes take effect on the next MCP request. Tokens can also be revoked individually or disabled together.

| Scope | MCP access |
| --- | --- |
| `hosts:read` / `hosts:write` | List and inspect web hosts; create, update, enable, disable, or delete hosts. Write actions are staged for Apply. |
| `protection:read` / `protection:write` | Read or update global web protection and manual IP/DNS lists. Write actions are staged for Apply. |
| `certificates:read` / `certificates:write` | Read certificate and ACME-authority information or replace ACME authorities. Write actions are staged for Apply. |
| `certificates:renew` / `certificates:upload` | Force certificate renewal or upload a root CA, respectively. |
| `settings:read` / `settings:write` | Read non-secret settings, update log retention immediately, or stage client-IP and forwarding changes. |
| `logs:read` | Read recent access logs for a selected web host; sensitive request headers are excluded. |
| `logs:service` / `logs:oidc` | Read Caddy service logs or OIDC events, respectively. |
| `reports:read` | Read component versions and pending changes; create security, geographic access, and MCP-usage reports. |
| `config:apply` | Apply all pending Caddy changes, including those created by other users. |
| `auth:read` / `auth:write` | Read or update the website OIDC provider configuration. |
| `tokens:read` / `tokens:write` | Read MCP token metadata or manage other tokens within the caller's own permissions. |
| `admin:read` / `admin:write` | Read or update the administrator login and its OIDC settings. |
| `interface:write` | Update web interface exposure and interface preferences. |

MCP request totals, successes, failures, response bytes, recent calls, and per-tool usage are retained in the MCP report. MCP callers receive only the tools allowed by their token scopes.

### MCP tool reference

Call `POST /mcp` with `Authorization: Bearer <token>` and `Content-Type: application/json`. The endpoint supports `initialize`, `tools/list`, and `tools/call`. Tool results contain JSON encoded as text in the MCP `content` array. IDs returned by the host tools identify web hosts; they are not necessarily identical to their display addresses.

| Tool | Required scope | Arguments | Result or action |
| --- | --- | --- | --- |
| `list_web_hosts` | `hosts:read` | None | List managed hosts and certificate metadata. |
| `get_web_host` | `hosts:read` | `id`: host ID | Read one host and its certificate metadata. |
| `create_web_host` | `hosts:write` | `site`: complete host configuration | Create a host and stage the change. |
| `update_web_host` | `hosts:write` | `id`: host ID; `site`: complete host configuration | Replace the host configuration and stage the change. |
| `set_web_host_enabled` | `hosts:write` | `id`: host ID; `enabled`: boolean | Stage an enabled or disabled state. |
| `delete_web_host` | `hosts:write` | `id`: host ID | Stage host deletion. |
| `get_web_protection` | `protection:read` | None | Read the global policy, manual lists, external blocklists and blocked-entry count. |
| `get_external_blocklist_stats` | `protection:read` | None | Read matching blocked-request counts per external list from retained logs. |
| `update_global_web_protection` | `protection:write` | `webProtection`: policy object | Replace the global policy and stage the change; manual lists remain unchanged. |
| `update_manual_ip_lists` | `protection:write` | `manualIpLists`: complete array | Replace all manual allow/block IP and DNS lists and stage the change. |
| `replace_external_blocklists` | `protection:write` | `externalBlocklists`: complete array of `{name, url}` | Replace the configured external feeds, fetch new entries and stage the change. |
| `refresh_external_blocklists` | `protection:write` | None | Refresh configured feeds and stage the updated rules. |
| `list_certificates` | `certificates:read` | None | List authorities and hosts with certificate metadata. |
| `replace_acme_authorities` | `certificates:write` | `authorities`: complete array | Replace configured ACME authorities and stage the change. |
| `renew_certificate` | `certificates:renew` | `id`: host ID | Remove the existing local certificate, reload Caddy and trigger renewal; a reload failure can leave the files removed. |
| `upload_root_ca` | `certificates:upload` | `filename`, `certificate`: PEM text | Upload a CA certificate without overwriting an existing filename. |
| `get_access_logs` | `logs:read` | `siteId`: host ID; optional `limit`: 1–200, default 50 | Read recent access-log entries for the host. |
| `get_caddy_service_logs` | `logs:service` | Optional `limit`: 1–200, default 50 | Read recent Caddy service logs. |
| `get_oidc_events` | `logs:oidc` | Optional `limit`: 1–200, default 50 | Read recent OIDC authentication events, potentially including user details. |
| `get_settings` | `settings:read` | None | Read selected non-secret settings. |
| `update_log_settings` | `settings:write` | `logRetention`: integer, minimum 25 | Update log retention immediately without a Caddy reload. |
| `update_client_ip_settings` | `settings:write` | `clientIp`: settings object | Replace visitor-IP and forwarding settings and stage the change. |
| `update_web_interface` | `interface:write` | `webInterface`: complete object including `tlsEnabled` | Replace management interface exposure settings and stage the change. |
| `update_interface_preferences` | `interface:write` | Optional `appName`, `hideLocalDashboardIps` | Update interface preferences immediately. |
| `get_auth_providers` | `auth:read` | None | Read the website OIDC provider without the client secret. |
| `update_auth_providers` | `auth:write` | `oidc`: complete provider object | Replace the website OIDC provider and stage the change; an empty client secret preserves the existing one. |
| `get_admin_authentication` | `admin:read` | None | Read administrator login settings without secrets. |
| `update_admin_authentication` | `admin:write` | Optional `username`, `password`, `oidc` | Update the administrator login immediately; environment-managed credentials cannot be changed. OIDC is a replacement object. |
| `list_mcp_tokens` | `tokens:read` | None | List token metadata without secrets or hashes. |
| `create_mcp_token` | `tokens:write` | `name`; `scopes`: array | Create a token with a subset of the caller's scopes; the secret is returned once. |
| `update_mcp_token` | `tokens:write` | `id`, `name`, `scopes` | Change another token's name and scopes without rotating it. |
| `revoke_mcp_token` | `tokens:write` | `id` | Revoke another token. |
| `get_component_versions` | `reports:read` | None | Read current CaddyMGM, Caddy and Go versions. |
| `get_pending_changes` | `reports:read` | None | Read the summary of changes waiting to be applied. |
| `apply_pending_changes` | `config:apply` | None | Apply all pending changes, including changes staged by other users. |
| `get_security_report` | `reports:read` | Optional `period`: `1h`, `6h`, `1d`, `7d`, `30d` (default `1d`); `siteId`: host ID; `eventLimit`: 0–100 (default 20) | Create a report from retained access logs. |
| `get_geo_access_report` | `reports:read` | Optional `limit`: 1–200, default 25 | Report locations and top IPs from retained access logs. |
| `get_mcp_usage_report` | `reports:read` | None | Read recorded request totals, results, response bytes and tool usage. |

For example, send these JSON-RPC request bodies to `/mcp`:

```json
{"jsonrpc":"2.0","id":1,"method":"tools/list"}
```

```json
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_security_report","arguments":{"period":"1d","eventLimit":10}}}
```

```json
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"set_web_host_enabled","arguments":{"id":"example.com","enabled":false}}}
```

The ID in the last example is illustrative: obtain the actual ID with `list_web_hosts`. For `create_web_host` and `update_web_host`, `site` supports fields such as `address`, `mode`, `upstream`, `enabled`, `tlsMode`, `acmeIssuerId`, `tlsMinVersion`, and `tlsMaxVersion`. The full input structure is defined by `sitePayload` in `caddymgmdev/cmd/server/main.go`. `update_web_host` is a replacement, not a partial patch: omitted fields may revert to defaults, so read the current configuration and supply all values to preserve. Similarly, list and authority update tools replace their entire arrays; include entries that should remain.

Caddy-affecting MCP changes are saved as **Pending changes**. Review them with `get_pending_changes` or in the web interface, then use **Apply changes** in the web interface or `apply_pending_changes` with the separate `config:apply` scope. Applying affects all pending changes, including changes made by others. Applying a host deletion also removes its managed log and locally managed certificate files when applicable. Certificate renewal is an immediate operation rather than a staged change.

Token management cannot change or revoke the caller's own token, grant permissions the caller lacks, or manage a token that has permissions the caller lacks. New scopes are unchecked by default. Administrator authentication changes take effect immediately; an empty OIDC client secret preserves the existing secret, and authentication enablement flags are controlled by the environment.

The MCP usage report retains at most the latest 10,000 recorded requests. It reports response bytes, not AI model tokens or model costs. Request-level authentication, token management and scoped authorization are independent of those usage figures.

## Screenshots

| View | Preview |
| --- | --- |
| **Login**<br>Authenticate through the local administrator account before opening the management interface. | <img src="./caddymgmdev/cmd/server/web/login.png" alt="CaddyMGM login interface" width="760" /> |
| **Dashboard**<br>See all managed web hosts and their current state at a glance. | <img src="./caddymgmdev/cmd/server/web/dashboard.png" alt="CaddyMGM Dashboard interface" width="760" /> |
| **Web Hosts**<br>Create and edit reverse proxies and static websites from the rule editor. | <img src="./caddymgmdev/cmd/server/web/web-hosts.png" alt="CaddyMGM Web Hosts interface" width="760" /> |
| **Certificates**<br>Manage built-in and custom ACME authorities and inspect issued certificates. | <img src="./caddymgmdev/cmd/server/web/certificates.png" alt="CaddyMGM Certificates interface" width="760" /> |
| **Logs**<br>Follow the Caddy service log and per-host access logs in realtime. | <img src="./caddymgmdev/cmd/server/web/logs.png" alt="CaddyMGM Logs interface" width="760" /> |
| **Settings**<br>Configure authentication, the management interface, and log retention. | <img src="./caddymgmdev/cmd/server/web/settings.png" alt="CaddyMGM Settings interface" width="760" /> |

## Quick Start

1. Create the local Compose and environment files from their templates:

```bash
cp compose-template.yml compose.yml
cp .env.example .env
```

2. Start CaddyMGM:

```bash
docker compose up -d --build
```

3. Open:

```text
http://localhost:8080
```

4. Log in with the credentials from `.env`.

For remote access, publish CaddyMGM only behind HTTPS.
Local `http://localhost:8080` access remains supported for development on the same machine.

## Integrated GeoLite2 Database Updates

Create a free MaxMind account and license key, set `MAXMIND_ACCOUNT_ID` and `MAXMIND_LICENSE_KEY` in `.env`, then rebuild and start CaddyMGM:

```bash
docker compose up -d --build
```

CaddyMGM runs the official `geoipupdate` client inside the CaddyMGM container and refreshes `GeoLite2-City` every 72 hours. The database remains outside the image under `./caddymgm/geoip/GeoLite2-City.mmdb`. No separate updater service is required. Without the database, the dashboard displays a configuration notice and all other features remain available. Client IPs are read only from the retained local Caddy logs and returned only by the authenticated dashboard API.

## Web Protection

`Web Protection` is a main navigation page for global protection defaults. Its country picker is generated from the installed GeoLite2 database and displays searchable country or territory names, ISO codes, checkboxes, and flag images. Country rules can either block only the selected countries or allow only the selected countries. Global rules also support blocked public IP addresses or CIDR ranges and a higher-priority IP/CIDR allowlist. Individual web hosts inherit these defaults unless `Web Hosts -> Advanced -> Web Protection` enables an explicit override.

The `External Blocklists` subpage accepts administrator-defined feeds with a descriptive name and HTTPS URL. Entries can be added and removed in the table. It shows the deduplicated total of blocked IPs, the entry count, retained-log request blocks, and last successful update per feed, and provides a per-feed update action as well as an update-all action. CaddyMGM rejects URLs that target or resolve to local and private addresses, validates and deduplicates public IP/CIDR entries, rejects oversized responses, and keeps the previously active rules if a refresh fails. External entries extend the global blocked-IP rules; the allowlist continues to take priority.

## Optional Caddy Service

If you also want Docker Compose to run Caddy, enable the profile:

```bash
COMPOSE_PROFILES=docker-caddy docker compose up -d --build
```

The Compose-managed Caddy service is built from the official, version-pinned Caddy image and includes the Geo-IP module required for country-based access controls. Release workflows publish the custom image under `ghcr.io/thetaran/caddymgm-caddy` with a CaddyMGM release-specific tag, an immutable Caddy/module tag where available, and a `latest` tag. The production template defaults to the release-specific tag so rebuilt Go security updates reach Caddy even when the Caddy and module versions remain unchanged. Existing `CADDY_GEOIP_IMAGE_TAG` overrides take precedence and must be updated separately. The Caddy image and module versions are fixed through `CADDY_VERSION` and `CADDY_GEOIP_MODULE_VERSION`; the scheduled component check opens one GitHub issue whenever Caddy, the Geo-IP module, GeoIP Update, or Go has an update available. The GeoLite2 database remains a read-only runtime mount at `/geoip/GeoLite2-City.mmdb`, so database refreshes do not rebuild the Caddy image.

The scheduled GitHub workflow `Check component versions` compares the pinned Caddy, Geo-IP module, GeoIP Update, and Go versions with their latest upstream versions every Monday. When an update is available, it creates or refreshes one GitHub issue; it never updates images or publishes a release automatically. Dependabot checks Go modules, GitHub Actions, and untracked Alpine base-image updates weekly through pull requests.

This publishes:

- `80` for HTTP
- `443` for HTTPS
- `8080` for the management entrypoint through Caddy

## Runtime Folders

The repository root is the runtime structure:

| Path | Purpose |
| --- | --- |
| `./caddy-config` | External Caddy configuration |
| `./caddy-data` | Caddy data, certificates, state, Root CAs, and local static site files |
| `./caddy-logs` | Website access logs and Caddy service log |
| `./caddymgm` | CaddyMGM settings file |
| `./caddymgmdev` | Go source code, frontend, and Docker build context |

## Important Files

| File | Description |
| --- | --- |
| `./caddy-config/Caddyfile` | Main Caddyfile managed by CaddyMGM |
| `./caddymgm/caddymgm-settings.json` | Persistent CaddyMGM settings |
| `./caddymgm/auth-providers.json` | Automatically managed central OIDC provider configuration; exists only while Central Website SSO is enabled |
| `./caddymgm/oidc-audit.log` | Automatically managed OIDC authentication audit log; no Compose variable is required |
| `./caddy-logs/caddy-service.log` | Caddy runtime/service log |
| `./caddy-logs/<domain>.access.log` | Per-host JSON access log |
| `./caddy-data/site` | Document roots for local static sites served by Caddy under `/srv` |
| `./caddy-data/ca-certificates` | Custom Root CA certificates mounted for Caddy and CaddyMGM |

## Caddy Integration Modes

| Mode | Behavior |
| --- | --- |
| `file` | Only writes the Caddyfile |
| `native` | Writes the Caddyfile and reloads a native or remote Caddy via Admin API |
| `docker` | Writes the Caddyfile and reloads the Compose Caddy service via Admin API |
| `api` | Same behavior as API-driven mode for a reachable Caddy Admin API |

## Per-Web-Host TLS Controls

TLS remains disabled for newly created web hosts. After TLS is enabled and an ACME authority is selected, each host can optionally restrict its accepted TLS protocol versions under `Web Hosts -> Advanced`. Cipher suites remain securely managed by Caddy.

### Protocol versions

The minimum and maximum protocol versions can independently use `Caddy default`, `TLS 1.2`, or `TLS 1.3`.

- `Caddy default` currently means a minimum of TLS 1.2 and a maximum of TLS 1.3. These defaults come from Caddy and may evolve with future Caddy security updates.
- Leave both fields at `Caddy default` to inherit those current secure defaults automatically. This is the recommended setting unless a specific security or compatibility policy requires fixed values.
- Set the minimum to `TLS 1.2` and maximum to `TLS 1.3` to explicitly allow both supported versions.
- Set both fields to the same version to allow only that protocol version.
- The minimum version cannot be higher than the maximum version.

CaddyMGM validates protocol ranges before writing the Caddyfile. The settings survive Caddyfile read/write cycles and also remain enforced while a host is disabled and serves the managed unavailable page. Certificate issuance and ACME authority selection are independent from these protocol restrictions.

## Security Header Profiles

The `Security header profile` setting is configured per web host under `Web Hosts -> Advanced`. The default is `Off`, which means CaddyMGM does not add or replace managed security headers and leaves the upstream application's response headers unchanged.

### Standard (Recommended)

The Standard profile provides broadly compatible browser protections:

- removes the `Server` response header
- sets `X-Content-Type-Options: nosniff` to prevent MIME type sniffing
- sets `Referrer-Policy: strict-origin-when-cross-origin` to limit referrer details sent across origins
- sets `X-Frame-Options: SAMEORIGIN` to allow framing only by the same origin

### Strict

The Strict profile provides stronger restrictions:

- removes the `Server` response header
- sets `X-Content-Type-Options: nosniff`
- sets `Referrer-Policy: no-referrer` so no referrer information is sent
- sets `X-Frame-Options: DENY` to prevent all framing
- sets `Permissions-Policy: camera=(), geolocation=(), microphone=()` to disable those browser features
- sets the following Content Security Policy:

```text
default-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; object-src 'none'; img-src 'self' data: https:; font-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self' https: wss:
```

The Strict profile can break applications that require external scripts, CDNs, embedded frames, inline JavaScript, external API connections, or restricted browser capabilities. Use Standard as the normal starting point and enable Strict only after testing the application. HSTS is configured separately through `HTTP Strict Transport Security (HSTS)` and is not part of either security header profile.

## Response Compression

Response compression is configured per web host under `Web Hosts -> Advanced`. The default is `Off`, so existing hosts keep their current behavior until compression is explicitly enabled.

| Profile | Caddy directive | Behavior |
| --- | --- | --- |
| `Off` | none | Does not add managed response compression. |
| `Gzip` | `encode gzip` | Provides broadly compatible compression for suitable responses. |
| `Zstandard + Gzip (Recommended)` | `encode zstd gzip` | Prefers Zstandard when the client supports it and falls back to Gzip. |

Caddy negotiates the encoding from the client's `Accept-Encoding` header and only compresses suitable response types. Text-based content such as HTML, CSS, JavaScript, JSON, XML, and SVG usually benefits most. Files that are already compressed, including JPEG, PNG, MP4, ZIP, and most PDFs, generally see little or no benefit.

Brotli is intentionally not offered because it is not included in the standard Caddy image used by this project and would require a custom Caddy build. A managed compression profile cannot be combined with a manual `encode` directive under `Additional settings`; remove the manual directive before enabling managed compression.

## Central Website SSO

CaddyMGM can protect multiple web hosts through one central OIDC client. Configure an HTTPS SSO Base URL such as `https://sso.example.com` under `Settings -> Authentication -> SSO / OIDC`, then register exactly this callback at the identity provider:

```text
https://sso.example.com/.caddymgm/auth/callback
```

Enable `SSO / OIDC` on each web host that should require authentication. The first login creates a central SSO session. Access to another protected host uses a short-lived, single-use, host-bound ticket to establish a separate secure cookie for that host. The identity provider controls which users may use the OIDC client.

## Web UI Notes

- `Dashboard` shows Top IPs with combined scope (`All`, `Internal`, `External`), web-host, and 10/25/50/100-entry filters. Host selection recalculates request counts and ranking for that host.
- Private client IPs are included in Top IPs but are not plotted on the public GeoLite2 map.

- New web hosts have logs enabled by default.
- New web hosts have TLS disabled by default.
- TLS is only requested when you enable it for a host and select an ACME authority.
- Static websites must use a document root under `/srv` inside the Caddy container.
- `Certificates` shows configured ACME authorities and issued certificates.
- `Logs` uses horizontal tabs for realtime Caddy service logs, website access logs, and OIDC authentication events.

## Authentication

CaddyMGM supports:

- local username/password login
- OIDC login
- both at the same time

The login page changes automatically based on your `.env` settings.

## Custom ACME Root CAs

If your ACME server uses a private Root CA:

1. place the certificate in `./caddy-data/ca-certificates`
2. or upload it in `Certificates`
3. reference it in the ACME authority

Supported file types:

- `.crt`
- `.cer`
- `.pem`

Inside the container these files are available under:

```text
/ca-certificates
```

## Compose and Environment Variables

The following variables are used by Docker Compose and CaddyMGM.

| Variable | Default | Description |
| --- | --- | --- |
| `PUID` | `1000` | User id used for container file ownership |
| `PGID` | `1000` | Group id used for container file ownership |
| `CADDYMGM_ADMIN_USER` | `admin` | Initial local admin username |
| `CADDYMGM_ADMIN_PASSWORD` | required for first startup | Initial local admin password; no default password is generated |
| `CADDYMGM_AUTH_ENABLED` | `true` | Enables the login portal |
| `CADDYMGM_LOCALAUTH_ENABLED` | `true` | Enables local username/password login |
| `CADDYMGM_ALLOW_INSECURE_HTTP` | `false` | Allows remote login over unencrypted HTTP for initial setup; disable after HTTPS is configured |
| `CADDYMGM_OIDCAUTH_ENABLED` | `false` | Enables OIDC login |
| `CADDYMGM_CADDY_MODE` | `file` | Caddy integration mode |
| `CADDYMGM_CADDY_API_URL` | `http://caddy:2019` in example | Caddy Admin API URL for reloads |
| `CADDYMGM_TRUSTED_PROXIES` | empty | Comma-separated proxy IPs, CIDRs, or hostnames allowed to supply forwarded HTTPS headers |
| `CADDYMGM_ACCESS_LOG_DIR` | `/logs` | Directory from which CaddyMGM reads website logs |
| `CADDYMGM_GEOIP_DB_PATH` | `/caddymgm/geoip/GeoLite2-City.mmdb` | Local MaxMind GeoLite2 City database used by the dashboard map |
| `MAXMIND_ACCOUNT_ID` | empty | Free MaxMind account ID used by the integrated GeoLite2 updater |
| `MAXMIND_LICENSE_KEY` | empty | MaxMind license key used by the integrated GeoLite2 updater |
| `CADDYMGM_CADDY_DATA_DIR` | `/caddy-data` | Directory used to inspect certificate data |
| `CADDYMGM_CA_CERT_DIR` | `/ca-certificates` | Directory for uploaded or mounted Root CAs |
| `CADDYMGM_STATIC_ROOT_BASE` | `/srv` | Allowed base path for static website document roots |
| `CADDYMGM_WEB_LISTEN` | `:8080` | Internal listen address of the Go web server |
| `CADDYMGM_WEB_PORT` | `8080` | Public management port used through Caddy |
| `CADDYMGM_SETTINGS_PATH` | `/caddymgm/caddymgm-settings.json` | Path to the CaddyMGM settings file |
| `CADDY_ACCESS_LOG_DIR` | `/logs` | Directory written into generated Caddy log directives |
| `COMPOSE_PROFILES` | `docker-caddy` in example | Start optional Compose services such as Caddy |
| `CADDY_IMAGE` | `caddymgm-caddy:development` | Locally built Caddy image including the Geo-IP module |
| `CADDY_VERSION` | `2.11.9` | Version-pinned official Caddy base image used for the local build |
| `CADDY_GEOIP_MODULE_VERSION` | `v0.6.0` | Version-pinned Geo-IP Caddy module used for the local build |
| `CADDY_HTTP_PORT` | `80` | Host port mapped to Caddy HTTP |
| `CADDY_HTTPS_PORT` | `443` | Host port mapped to Caddy HTTPS and HTTP/3 UDP |

## Example `.env`

```text
PUID=1000
PGID=1000
CADDYMGM_ADMIN_USER=admin
CADDYMGM_ADMIN_PASSWORD=replace-with-a-strong-password
CADDYMGM_AUTH_ENABLED=true
CADDYMGM_LOCALAUTH_ENABLED=true
CADDYMGM_ALLOW_INSECURE_HTTP=true
CADDYMGM_OIDCAUTH_ENABLED=false
CADDYMGM_CADDY_MODE=file
CADDYMGM_CADDY_API_URL=http://caddy:2019
CADDYMGM_TRUSTED_PROXIES=caddy,caddy-admin
CADDYMGM_STATIC_ROOT_BASE=/srv
CADDYMGM_WEB_PORT=8080
COMPOSE_PROFILES=docker-caddy
```

`CADDYMGM_ALLOW_INSECURE_HTTP=true` is intended only for initial setup on a trusted network.
Set it to `false` and restart CaddyMGM as soon as HTTPS is available. Credentials and session
cookies are otherwise transmitted without transport encryption.
