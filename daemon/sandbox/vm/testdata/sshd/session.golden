#!/bin/sh
# Session entry of the node-managed guest sshd, its ForceCommand. sshd runs it
# through the login user's shell for every session, command and subsystem. It
# loads the terminal environment the node wrote beside it, enters the start
# directory and runs the client's command, or a login shell, in the user's shell.
if [ "${SSH_ORIGINAL_COMMAND+set}" = set ]; then distributed_command=1; else distributed_command=0; fi
. "${0%/*}/session.env" || exit 1
if [ -n "$distributed_start_dir" ]; then cd "$distributed_start_dir" || exit 1; fi
unset distributed_start_dir
if [ "$distributed_command" = 1 ]; then
  unset distributed_command
  exec "$SHELL" -c "$SSH_ORIGINAL_COMMAND"
fi
unset distributed_command
exec "$SHELL" -l
