# Browser launch requests

Inside a topic's sandbox, `BROWSER`, `GH_BROWSER`, and `npm_config_browser` name the
`distributed-browser` helper. Programs that invoke these launchers submit a browser request to the
operator's hub. The helper authenticates with the topic's credential (`DISTRIBUTED_VAULT_TOKEN`), so
a request belongs to the topic.

The desktop app opens and selects a native browser tab in the originating topic. If opening fails,
the topic's browser badge offers **Open** and **Dismiss**. A failed acknowledgment is retried
without reopening the page. Several desktop apps connected to the same hub can race and open the
same request.

## URL handling

Public HTTP(S) URLs open unchanged. Initial localhost, `.localhost`, and loopback IP URLs open
through the originating topic's relay, preserving their path, query, and fragment. Relay must be
configured. Other private-network addresses open unchanged and must be reachable from the operator's
machine.

Localhost OAuth callbacks are unsupported. Opening a public login page does not forward its eventual
callback to a node or guest. Public desktop tabs stop later loopback navigation and offer an
external-browser action. Existing relay tabs remain confined to their relay origin. Some
authentication providers reject embedded browsers; use the tab's external-browser action in that
case.

## Tool behavior

- npm uses its `browser` configuration; explicit command-line configuration can override the
  environment setting. A sandbox must supply npm for `npm login`.
- gh uses `GH_BROWSER`. Existing environment tokens can prevent `gh auth login` from starting an
  interactive login, including the sandbox's brokered credential.
- gcloud uses Python's `webbrowser` launcher and honors `BROWSER` when it attempts browser opening.
  Headless Linux suppresses launching even with `--launch-browser`; gcloud prints the URL instead.

distributed-sbx configures browser launching, not authentication completion or tool login
preconditions.

## Request lifetime

The helper exits successfully after hubd commits the request, not after a page loads or
authentication completes. An unavailable hub or invalid topic credential causes a nonzero exit;
there is no offline queue in the helper.

Accepted requests remain pending across disconnects, hubd restart, process exit, and Stop. Open or
Dismiss handles a request globally. Archive removes pending requests; topic deletion removes their
records. Handled request identities remain until topic deletion so repeated delivery cannot reopen
them.

The topic credential belongs to the sandbox's current preparation. Restart, Stop and Destroy &
recreate replace it; a process started before then is refused. Open a new shell to use the current
credential.
