//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// Rotating a minted secret on a VM that is already running, for SBX-27. The
// runtime resolves a secret at connection time, so replacing its value applies
// to every connection made after the change and to nothing already open. The
// guest holds the placeholder and only the placeholder, so nothing in it is
// rewritten and no process restarts — which is the whole reason a minted value
// can be short-lived at all.

// ReplaceSecretValues rewrites the value behind secrets the boot already
// registered on a topic's running VM. Placeholder and destinations are left
// exactly as they were: an empty AllowedHosts keeps the hosts the boot
// registered, and the placeholder is derived from the topic and the name, so
// there is nothing to restate. Restating the hosts is not an option — the boot
// registers a leading-dot destination as a host *and* a wildcard pattern, and a
// modification has no pattern field, so passing them would narrow the secret.
//
// That makes the call's whole set the caller's responsibility: the runtime
// refuses a name it does not already hold, because a new secret needs at least
// one destination, and one such name fails the modification for every name
// beside it. The caller passes only names the boot registered.
func (m *Manager) ReplaceSecretValues(ctx context.Context, topic string, generation uint64, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	sb, err := m.attachedTo(topic, generation)
	if err != nil {
		return err
	}
	specs := make(map[string]microsandbox.SecretModifySpec, len(values))
	for name, value := range values {
		specs[name] = microsandbox.SecretModifySpec{Value: value}
	}
	plan, err := sb.Modify(ctx, microsandbox.ModifyOptions{
		Secrets: specs,
		Policy:  microsandbox.ModificationPolicyNoRestart,
	})
	if err != nil {
		// Nothing here names a value: the SDK's errors carry the secret's name
		// and the reason, and this call's arguments are the values themselves.
		return fmt.Errorf("replace secret values on the running VM: %w", err)
	}
	if !plan.Applied {
		return fmt.Errorf("the runtime planned but did not apply %d secret change(s): %v",
			len(plan.Changes), plan.Conflicts)
	}
	return nil
}

// RemoveSecrets withdraws named secrets from a topic's running VM. The guest
// keeps the placeholder it was booted with; what stops is the substitution, so
// a request that used the value travels with the placeholder in it and is
// refused by whatever it was authenticating to, rather than silently
// authenticating with a value the operator withdrew.
func (m *Manager) RemoveSecrets(ctx context.Context, topic string, generation uint64, names []string) error {
	if len(names) == 0 {
		return nil
	}
	sb, err := m.attachedTo(topic, generation)
	if err != nil {
		return err
	}
	plan, err := sb.Modify(ctx, microsandbox.ModifyOptions{
		SecretsRemove: names,
		Policy:        microsandbox.ModificationPolicyNoRestart,
	})
	if err != nil {
		return fmt.Errorf("remove secrets from the running VM: %w", err)
	}
	if !plan.Applied {
		return fmt.Errorf("the runtime planned but did not remove %v: %v", names, plan.Conflicts)
	}
	return nil
}
