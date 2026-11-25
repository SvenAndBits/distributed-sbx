# Terminal shells

A terminal opens on a ready sandboxed topic and runs the first shell in the hub's list that the
guest has. The list is one setting for the whole fleet, under **Settings → Terminal shell**; the
guest resolves it on the image's login PATH. Open one with **+** in the topic's tab bar or **Open
terminal** on the topic dashboard. Stop, Restart, Destroy & recreate and deleting the topic end its
terminals.

A terminal starts in the topic's clone, or in the guest home for a topic without a project. It
carries the topic's Vault and MCP credentials (`DISTRIBUTED_VAULT_TOKEN`, `DISTRIBUTED_MCP_TOKEN`)
and the node endpoint.

## The list

Rows are tried top to bottom, and each is on or off. Drag a row to reorder; on the keyboard, focus
the row's drag handle, press Enter to lift, the arrow keys to move, Enter to drop. Every change is
saved as it is made; a custom path or argument list is saved when its field is left with something
new in it.

- **bash, zsh, fish, nu** are looked up by name where the terminal opens and run as login shells
  (`-l`). A name that is not on that PATH is passed over.
- **Custom** is your own program: absolute paths, one per line, tried in order, and one argument
  list applied to whichever path exists. Several paths because the same list serves every node and
  every image; `/opt/homebrew/bin/nu` on a Mac and `/usr/bin/nu` in an image are one entry.
- **sh** is always last and always on. It is the POSIX floor every host and every guest image
  carries, so the list can never end without a shell.

A fresh hub tries fish, zsh, then bash, with nu and Custom off.

## What a sandboxed terminal sees

The guest resolves the list on its login PATH, which is what `/etc/profile` sets — not what `direnv`
or `devbox` add once a shell is inside the project. A shell the image installs only through those is
not found at open time; install it where the login PATH sees it.

The default sandbox image carries every shell the list can name — fish, zsh, bash, nu and sh — so a
sandboxed terminal on it runs the first enabled entry; with the default list that is fish. fish,
zsh, bash and nu there open with one starship prompt, `/etc/starship.toml`; sh is bare.

The terminal's launch line names the shell that actually ran.

## Checkout environments

Interactive bash, zsh, fish and nu terminals in the default sandbox image load approved `.envrc`
files through direnv when entering a checkout. Approve a trusted file with `direnv allow` inside its
directory. An image of your own needs direnv and its shell hooks to do the same.
