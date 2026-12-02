---
default: housekeeping
---

Add the contributor licence agreement (`CLA.md`), `CONTRIBUTING.md` and a `CLA` workflow that sets a failing `CLA` commit status on a pull request until its author has signed the agreement, with a pull request that adds a signature file in a commit signed with their own key, and every commit carries a signature GitHub verified for a signer. `CODEOWNERS` requests the owner's review for the agreement, the signature files and the check, and `.github/rulesets/main.json` defines the ruleset that makes both binding once the repository can use rulesets.
