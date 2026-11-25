//go:build !darwin

package diag

import "context"

func DesktopSession(context.Context) bool { return false }
