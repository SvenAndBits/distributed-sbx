# Follow captured descendants across process-group changes

Status: accepted 2026-10-29

## The Problem

A descendant can call setsid or setpgid after ancestry capture but before its individual STOP. Its
native lifetime and private ownership are unchanged. Refusing that transition makes cleanup fail on
a tree that is still spawning detached children. Accepting it while delegating captured root-group
members to the final group KILL would leave escaped descendants alive.

## Options Considered

- Refuse a changed group and require another cleanup attempt: ordinary child startup can still race
  that attempt, without any actual loss of lifetime ownership.
- Refresh group membership after STOP and retain group-based signal delegation: another process can
  change a stopped child's group, so a separate group observation is not signal authority.
- **Validate the captured lifetime for individual signals, reclassify changed policy metadata, and
  individually kill every captured descendant before the checked root-group sweep.**

## Rationale

An individual signal targets a PID, not its process group. Native birth-token validation continues
to exclude replacements. A policy-enabled PTY confirms and reclassifies changed group metadata just
as it does changed executable or arguments. Protected, ambiguous and unstable transitions still
abort cleanup and release earlier temporary stops; group changes do not bypass protection.

The final checked root-group KILL retains its role for the terminal root and unlisted private
members. Each captured descendant receives its own lifetime-checked KILL and enters pending
confirmation immediately after that signal succeeds. This adds individual signals for descendants
that remain in the root group, rather than making stale group membership an ownership boundary.

The final group check validates native lifetime, group and parentage before consulting pending
custody. A matching pending lifetime has already passed the individual KILL boundary (or was
confirmed to be irreversibly exiting). It cannot resume userspace or become shared work. Its
executable metadata is no longer required, even when kernel teardown has not yet published
PF_EXITING or zombie state. Native query failures, unmatched lifetimes and untargeted processes
still require full classification. This exemption applies only to that process: the check continues
through its ancestors and independently inspects every other group member, including descendants
that might be protected. Confirmation custody remains until the targeted lifetime disappears.

## Notes

This follows ADR 0029 ("Preserve shared opencode services during session cleanup", deleted) and
[IDL 0040](0040-retain-killed-descendant-identities-until-confirmed-gone.md). Host PTYs and
host-side sandbox PTYs share this path; guest exec cleanup and VM shutdown remain separate. Real
bash, a gated native setsid helper and native process records exercise the transition without timing
assumptions. Package-level process tests cover the complete affected boundary; another node/hub
end-to-end test would not control this kernel observation order.
