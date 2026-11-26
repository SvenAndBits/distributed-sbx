#!/bin/sh
# Session entry of the node-managed guest sshd, its ForceCommand. sshd runs it
# through the login user's shell for every session, command and subsystem. It
# loads the terminal environment the node wrote beside it, enters the start
# directory and runs the client's command, or a login shell, in the user's shell.
#
# The login shell and the client's command are taken into the positional
# parameters before session.env is sourced, so no variable in it can replace
# them. sshd sets SHELL from the user's passwd entry and accepts no client
# environment (no AcceptEnv, PermitUserEnvironment no).
if [ "${SSH_ORIGINAL_COMMAND+set}" = set ]; then
  set -- "$SHELL" "$SSH_ORIGINAL_COMMAND"
else
  set -- "$SHELL"
fi
. "${0%/*}/session.env" || exit 1
if [ -n "$distributed_sshd_start_dir" ]; then cd "$distributed_sshd_start_dir" || exit 1; fi
unset distributed_sshd_start_dir
if [ "$#" = 2 ]; then exec "$1" -c "$2"; fi
exec "$1" -l
