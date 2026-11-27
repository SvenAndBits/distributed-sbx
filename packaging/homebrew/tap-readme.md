# distributed-sbx, for Homebrew

The [distributed-sbx](https://github.com/SvenAndBits/distributed-sbx) node and hub daemon, the
doctor that installs and diagnoses them, and the Claude Desktop helper, for macOS 26 or later.

This repository is generated. Every release of `SvenAndBits/distributed-sbx` overwrites the formulae
here — an edit made in this repository is an edit that the next release removes.

## Before you start

This tap and every formula's download are in **private** repositories, which Homebrew's own
downloader cannot authenticate to. The formulae use `gh` instead, and git clones the tap with the
`gh` login, so install it, log in and let git use it first:

```
brew install gh
gh auth login
gh auth setup-git
```

If you can `gh release list --repo SvenAndBits/distributed-sbx`, the formulae will work.

## Installing

Install the doctor, then let it install the rest:

```
brew tap SvenAndBits/distributed-sbx https://github.com/SvenAndBits/homebrew-distributed-sbx
brew trust svenandbits/distributed-sbx
brew install distributed-doctor
distributed-doctor install
```

`install` asks what this Mac runs — the hub, a node, the desktop app, or all three wired together —
and what each needs, shows a review, then installs the formulae and the cask, configures and enrols
them, and checks the machine. The hub's recovery code is shown once, at the end: keep it. From
another machine the hub is reached only through your own reverse proxy and TLS certificate.

Linux is not here on purpose: it has `.deb` packages, which know about systemd and about `/etc`. See
the main repository's README.

## Keeping it running

```
distributed-doctor check    # what is installed here, and what is wrong with it
distributed-doctor fix      # repair what check finds, after showing the plan
distributed-doctor update   # move this Mac to the latest release, after showing the plan
distributed-doctor update --check   # the plan, changing nothing
```

`--verbose` shows every check; `--json` is for anything that is not a person.

## Claude Desktop

`distributed-claude-desktop` lists the hub's topics as SSH hosts in Claude Desktop. The doctor does
not install it:

```
brew install distributed-claude-desktop
distributed-claude-desktop login --hub https://hub.example.com
brew services start distributed-claude-desktop
```

See
[Claude Desktop](https://github.com/SvenAndBits/distributed-sbx/blob/main/docs/claude-desktop.md).

## By hand

See
[Installing by hand](https://github.com/SvenAndBits/distributed-sbx/blob/main/docs/manual-install.md)
for daemon setup, node enrollment, and the hub daemon's container. The node and the desktop app are
for Apple Silicon only. The desktop app is available with `brew install --cask distributed`; follow
the cask's instructions if macOS blocks the first launch. `distributed-hubd` alone does not install
a user interface.
