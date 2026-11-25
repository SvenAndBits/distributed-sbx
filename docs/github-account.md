# GitHub connections

**Settings → GitHub connections** stores named connections for one or more GitHub accounts. Each
connection holds a personal access token or an OAuth authorization. Multiple tokens may belong to
the same account, for example when organizations require separate fine-grained tokens.

**Add connection** offers two ways to connect:

- **Authorize** runs the OAuth device flow: hubd shows a code, you enter it at
  `https://github.com/login/device`, and hubd collects the token. It asks for the `repo` scope.
- **Paste a token** stores a personal access token. A fine-grained token can be narrower than
  `repo`.

Hubd combines repositories from every connection, showing each repository once. Repository lookups
try account connections in creation order. A failed connection does not prevent other connections
from working. Repository listing errors name the connection. Organization approval and SSO
requirements still apply to each credential.

Rename changes a connection's label. Replace token and Re-authorize keep its identity and require
the same GitHub account. Authorizing the same account again updates its existing OAuth connection.
Check validates the token's account; it does not test access to every repository. Remove forgets the
local connection, without revoking the grant at GitHub or removing projects.

Tokens stay encrypted in hubd: topics do not receive them. The node account's CLI authentication and
sandbox per-repository clone credentials remain separate, as do provider logins. SSH registration
checks use public keys from each distinct connected account.

## Hubd GitHub request logs

Hubd logs each GitHub HTTP exchange at debug level, including redirect attempts, transport failures,
public SSH-key reads and OAuth device requests. Bounded operation classes and known connection
ID/revision or project ID identify the work; anonymous reads identify the configured instance.
Observed rate-limit headers distinguish missing values from zero. Tokens, request URLs and response
bodies are not included in these diagnostics.

Info-level acquisition summaries after catalog fetches and repository metadata fetches report
cumulative process-lifetime `requests_total` by operation. Do not add successive summaries together.
Connection pause extensions are also logged at info level with the resource,
primary/secondary/unknown kind and retry time. Counts cover only distributed-sbx's hubd requests,
not total GitHub account usage or requests made by other tools. Cache hits do not add requests or
acquisition summaries.

## Rate-limit pauses

Hubd pauses a credential's REST reads when its primary budget is exhausted or GitHub applies
secondary throttling. Other connections can still answer. Repository discovery, reconnect and Check
respect the same credential's REST pause. Check reports the applicable resource and retry time
instead of contacting GitHub while paused; when allowed, it validates freshly.

GitHub connections shows each active pause's resource, primary or secondary kind, and retry time.
Unknown classifications remain unknown. If GitHub supplies no usable deadline, the screen labels the
reset unknown and shows hubd's scheduled next attempt instead. A pause does not mean the token is
missing, and a permission denial alone does not pause the connection.

Repository catalog failures show the same facts for the affected connection. Expired warnings
disappear and the hub schedules one due catalog refresh without waiting for the five-minute
discovery interval. Recovery requires a fresh successful read; failed refreshes do not publish
expired catalog rows. Connection status polling reads local hubd metadata and does not contact
GitHub.

Pasted tokens and newly authorized OAuth tokens receive fresh validation without inheriting a stored
connection's pause. Failed validation does not store the token. OAuth device authorization requests
are not gated by API pauses. Public SSH-key lookups have a separate anonymous pause; registration
remains unknown for unread keys while paused, without marking an account unavailable.

## OAuth app client ID

Authorize needs a GitHub OAuth app owned by the operator, with **Enable Device Flow** checked.
Register one at `https://github.com/settings/applications/new`; the device flow uses no callback, so
any callback URL is accepted. Give hubd its client ID with `--github-client-id` or
`DISTRIBUTED_GITHUB_CLIENT_ID` in hubd's environment file. Without one, Authorize is disabled and
only a pasted token connects an account.

Hubd adopts the startup client ID on restart unless a change to the GitHub API or web URL is
pending. While either endpoint change is pending, device authorization keeps using the accepted
client ID with the accepted endpoints. Changing the client ID does not change existing tokens. See
[Hub startup configuration](hub-configuration.md).

For GitHub Enterprise, `--github-api` and `--github-web` name the server's API and OAuth endpoints.
Every connection uses this same server; GitHub Apps and simultaneous connections to different GitHub
servers are not supported.
