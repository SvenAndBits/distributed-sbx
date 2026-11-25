package opencodeserver

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// MinimumVersion is the oldest OpenCode whose native V2 APIs and store schema
// distributed-sbx supports.
const MinimumVersion = "2.2.6"

// CheckVersion fails unless text names a stable OpenCode at MinimumVersion or
// newer. It accepts a bare version, a "v" prefix and the `opencode --version`
// output "opencode v2.2.6".
func CheckVersion(text string) error {
	trimmed := strings.TrimPrefix(strings.TrimSpace(text), "opencode ")
	version, err := semver.StrictNewVersion(strings.TrimPrefix(trimmed, "v"))
	// Version handling: unrecognized output is not evidence of a supported native toolkit.
	if err != nil {
		return fmt.Errorf("could not determine OpenCode version from %q", text)
	}
	// Version handling: prereleases do not establish the stable native toolkit contract.
	if version.Prerelease() != "" || version.LessThan(semver.MustParse(MinimumVersion)) {
		return fmt.Errorf("OpenCode %s is not supported; require %s or newer", version, MinimumVersion)
	}
	return nil
}
