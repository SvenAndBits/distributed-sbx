# GitLab token connections

Hubd stores named personal access token connections for GitLab.com and self-hosted GitLab instances.
Multiple connections may belong to one account. Tokens are encrypted in hubd and are not sent to
nodes or topics.

In **Settings → GitLab connections**, choose **Add connection**, enter a connection name, the
instance base URL (default `https://gitlab.com`) and a personal access token, then choose **Link
GitLab**. A GitHub connection is not required. Each row shows its name, GitLab username and full
instance URL, including a deployment path or port.

Use **Rename**, **Replace token**, **Check** or **Remove** on the connection's row. Replacement
shows the saved instance and account; it does not allow choosing a different instance. Saved tokens
are never displayed or prefilled. Failed operations stay visible so they can be corrected or
retried.

## Projects

Projects combines member repositories from all GitHub and GitLab connections. A GitLab connection is
sufficient without GitHub. Nested groups retain their full namespace. A failed connection is
reported separately; repositories returned completely by other connections remain available.
Removing a connection does not delete topics, saved project settings or checkouts.

New topic lists projects without provider groups. When two projects have the same namespace, an
origin subtitle distinguishes them, including the instance when necessary. Project identity includes
the provider, full instance base URL and GitLab project ID, not the connection's label.

Each connection identifies an HTTPS instance base URL and a numeric GitLab user ID. Instance URLs
may include a deployment path and a custom port. Certificates must be trusted by the hubd operating
system; install private certificate authorities in its normal trust store. Plain HTTP and disabling
certificate verification are not supported.

Adding or replacing a token validates the account with GitLab. Replacement keeps the connection's
ID, name and original link time, requires the same instance and numeric account, and updates a
changed username. Rename changes only the local label. Check validates the account, not access to
every repository or the account's SSH configuration. Remove forgets the local token without revoking
it at GitLab or changing GitHub connections.

Use a personal access token with `read_api` for account and repository metadata. Source acquisition
over HTTPS also needs `read_repository`. No write API scope is required. Project/group access-token
workflows and OAuth are not supported.

## Host checkout

Install `glab` 1.128.0 on the node and authenticate as the node service user for that instance. Host
topics run `glab repo clone` using that user's configured Git protocol and credentials. An HTTPS
checkout needs the user's Git credential helper; an SSH checkout needs the user's SSH configuration.
The hub's account token is not copied to the node's CLI configuration. Preparation never opens an
interactive login or retries a failed clone using another protocol.

For HTTPS, the node user can configure both CLI authentication and Git's helper with `glab auth
login --hostname <gitlab-host> --git-protocol https --setup-git-credential-helper`. Use the service
user's home and configuration, not an unrelated administrator's login.

For a deployment under a URL prefix, configure glab's `subfolder` and API host/port to match the
instance. One glab hostname configuration identifies one deployment. Hubd may list several
deployments on one hostname, but a node refuses a checkout that conflicts with its glab
configuration instead of using another deployment's credentials. GitLab host checkouts use
`<projectDir>/<instance folder>/<full namespace>`. The instance folder removes `https://` and
replaces `:` and `/` with `_`: `https://git.corp:8443/gitlab` becomes `git.corp_8443_gitlab`.

## Sandbox access

Configure a separate project clone PAT in the project's credentials. Account-listing connections are
not clone credentials. The initial checkout uses HTTPS with the project PAT substituted by the
runtime proxy; the guest receives only a placeholder. No `glab auth login` is needed inside a
sandbox. The default project image includes glab; custom images for GitLab topics need it too.
distributed-sbx does not generate glab login configuration. Glab may create its own unauthenticated
default files when it first runs.

The clone grant is automatic. To authorize GitLab API operations through glab, declare
`secrets.services: [gitlab]` in the project's sandbox configuration and give its project PAT
`read_api` as well as repository-read access. Guest glab uses the selected instance and HTTPS Git
protocol automatically. A clone-only PAT with `read_repository` can clone without metadata API
permissions.

Storing a PAT for one project does not restrict it to that project: GitLab's issuer permissions
remain the access boundary. Proxy substitution is hostname-wide, not restricted to a repository,
deployment path or port. Conflicting credentials for one hostname are rejected rather than silently
replaced. Optional managed SSH remains independent of the initial clone and requires its own keys,
trust and network access.
