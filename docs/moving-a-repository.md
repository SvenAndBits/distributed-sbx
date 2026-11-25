# Moving a repository

A repository transferred or renamed within one GitHub or GitLab instance keeps its upstream numeric
ID, and the hub finds it by that provider-scoped identity. A transfer to another instance is a
different project. Until the operator presses **Move**, the hub keeps everything about the project
under the old name: its topics, clone token, icon, favourite and remembered node. A topic started
under the new name before then is refused by the node, because the checkout's `origin` still names
the old repository.

## Finding a move

The hub looks when it refreshes the provider's repository catalog. A project is moved when its
provider lists its ID under another name, or when the provider, asked about a project it did not
list — by id when the hub knows it, by name when it does not — answers with a repository called
something else now. A project started under the new name whose id another project already holds is
that other project's new name, and the other project has moved to it. A name that differs from
GitHub's only in case is the same repository, not a move. GitLab namespace comparison retains case
and nested groups. A repository the provider refuses to describe on its own, such as one in an
organisation that wants SAML sign-in, is skipped until the next time. The project then carries a
notice on the Projects screen and on its own page, and its card says where it moved.

A move is refused when the new name is already a project the hub knows as a different repository:
merging the two would put two repositories' topics and tokens under one name. The notice shows the
conflicting upstream IDs. Reusing a namespace for a different upstream ID never rebinds the old
project's saved data; the replacement is a separate local project. A move is also refused while a
third project holds the repository's id — the same repository under yet another name — which has its
own notice to move first. A refused move offers no Move, only **Try again**, which asks the provider
about the projects the refusal rests on; when the refusal no longer holds, the notice becomes an
ordinary move.

## What Move does

On the hub, in one step:

- The project takes the new name. When a project with the new name already exists — a topic was
  started under it — the old project is merged into it: where both hold the same setting (clone
  token, icon, favourite, remembered node), the new name's is kept; topics and everything else move
  across.
- The stored clone token is checked against the new name, so the project page shows what it can do
  there.

On every node, the checkout of the old name has its `origin` pointed at the new name, keeping the
remote's form (`https://…` or `git@…`). The checkout stays where it is, so running topics keep their
directory. A node that is away takes its part when it reconnects, before its topics are checked;
until then the notice says which node's `origin` still names the old repository. Forgetting a node
drops the part it still owes.

A checkout under the old directory name whose `origin` names another repository, or none, is not
this project's checkout: the node leaves it alone and has nothing to move. A checkout of the old
repository whose `origin` is an `https` URL with a credential in it is left alone too — repointing
it would put the credential in `git`'s arguments. The notice then stays, naming that node, until the
`origin` is set right by hand and the node is asked again (on reconnect, or with **Move**), or the
node is forgotten.

Sandboxed topics initially clone over HTTPS from validated provider metadata, using their separate
project PAT. A new sandbox after Move uses the new source URL. An existing sandbox keeps its
boot-pinned source and existing origin until restart; whether its old origin still works depends on
the provider's redirects.

The next topic under the new namespace checks it out at that namespace's path: moving `acme/api` to
`other/service` on GitHub uses `<project dir>/github.com/other/service`. The checkout at `<project
dir>/github.com/acme/api` keeps serving the topics that already use it.
