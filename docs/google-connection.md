# Connecting Google

The Google connection belongs to hubd. It authorizes cloud delegation using the operator's Google
identity; distributed-sbx's own operator login remains the hub password.

## Set up the OAuth client

Create a Google OAuth **Web application** client in one GCP project. One client can cover identities
and resources in several projects. For a company-owned app, choose an Internal audience where the
organization permits it.

In the hub, open **Settings → Google Cloud Platform (GCP) integration → Configure OAuth client**.
Choose **Upload JSON** for the Web application's downloaded credentials, or enter the client ID and
secret manually, then choose **Save client**. Uploading a file alone does not change the connection.
The importer accepts Web application documents up to 64 KiB; service-account keys and installed-app
client documents are different credentials and are refused. Register the exact **Callback URL**
shown there under the client's authorized redirect URIs in Google Auth Platform. distributed-sbx
requests `openid`, `email`, and `https://www.googleapis.com/auth/iam`.

The callback field has a **Copy** action. A notice that a callback is absent from an uploaded file
describes that file's metadata, which may be older than the current Google Console settings. The
OAuth client's project ID does not select a topic's default project. Uploaded authorization and
token endpoint URLs are ignored; distributed-sbx uses Google's fixed endpoints.

The desktop app opens Google in the system browser, and Google returns through a temporary loopback
listener at `http://127.0.0.1:43917/oauth/google/callback`. The original desktop connection retains
its cookie jar when completing the request. The listener closes on completion or cancellation. The
callback does not require a public hubd URL.

Each hubd installation keeps its own authorization. Company OAuth-app approval and session policies
still apply.

## Connect and reconnect

Choose **Connect Google** and approve the Google consent screen. hubd verifies the human identity
and keeps the refresh credential using its existing encrypted-secret storage. The client secret and
refresh credential are never returned by the status API or sent to nodes.

Connected accounts expose **Check connection**, configuration, reconnect, details and disconnect
through **⋯**. Unconfigured accounts show only **Configure OAuth client**; configured but unlinked
accounts show **Connect Google**. Actions that do not apply to the current state are hidden.

**Check connection** verifies refresh. A successful check is not an inventory of effective IAM
permissions. Service-account impersonation separately requires the connected human to have Token
Creator on the intended account, whose own resource IAM bindings determine what it can do.

Use **Reconnect Google** when Google requires a new login. Reconnecting retains the same human
identity; disconnect first to choose a different account. Replacing the OAuth client disconnects its
previous authorization.

Login attempts expire after five minutes and belong to the operator session that started them.
Overlapping starts—including a late request from a cancelled or reloaded app—have independent states
and PKCE verifiers. Completing an attempt consumes it once. The first successful completion changes
the one Google connection and invalidates the other attempts; disconnecting or replacing the OAuth
client also invalidates them. Ordinary refresh-token rotation retains the source revision.

hubd allows at most 32 unconsumed attempts across authenticated callers. At capacity, new starts
return HTTP 429 without evicting an existing attempt. Complete an attempt or wait for its expiry;
expired attempts are purged on the next start. Pending attempts are memory-only and do not survive a
hubd restart. Cancelling in the app discards its answer promptly even if native HTTP continues.

**Disconnect** removes hubd's renewable Google authorization while retaining the client
configuration. Already issued service-account tokens can remain usable until their expiry; accepted
cloud jobs are not cancelled by disconnecting.

## Return to the desktop app

After an accepted Google callback, distributed-sbx restores and focuses the window that started the
login. Its authenticated renderer still completes the token exchange with hubd. The temporary
browser page says **Authorization received**; that confirms receipt of the code, not a successful
exchange or verified IAM permissions. A declined request shows **Authorization unsuccessful** and
returns focus to the originating window's error state.

The page removes the callback query from browser history and attempts to close itself. Browsers can
refuse script closure of an OS-opened tab. **Return to Distributed** uses the activation-only
`distributed://activate` link when the tab stays open. It carries no credentials or navigation
destination and is not the OAuth redirect URI registered with Google.

The desktop app's package metadata registers the OS handler for the activation link. Automatic focus
returns to the originating app/profile; an explicit activation link follows the OS-registered
installation, which can differ when stable, prerelease and isolated profiles coexist.

macOS may foreground its registered application before delivering a URL, including a malformed one.
distributed-sbx still rejects links other than the exact activation URL; rejected links do not
authenticate, navigate, or change the selected hub. URL validation does not prevent this OS-owned
foreground behavior.
