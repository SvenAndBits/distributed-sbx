package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Which hubs the desktop application points at.
//
// The app keeps its hub profiles in profiles.json in its Electron profile
// (userData), written by the main process in app/. Each profile is bound to
// one hub for its whole life; the doctor reports every profile's alias and
// address and reads nothing else from the file.

// appProfilesFile is the file the desktop shell keeps its hub profiles in,
// inside userData.
const appProfilesFile = "profiles.json"

// HubProfile is one of the desktop application's hub profiles.
type HubProfile struct {
	// Alias is the name the operator gave the profile.
	Alias string `json:"alias"`

	// URL is the hub's address.
	URL string `json:"url"`
}

// appProfile is where Electron keeps the application's profile: userData in
// Electron's terms, named after productName.
func (m Machine) appProfile() (string, error) {
	home, err := m.home()
	if err != nil {
		return "", err
	}

	if m.goos() == "darwin" {
		return filepath.Join(home, "Library", "Application Support", appProduct), nil
	}

	return filepath.Join(home, ".config", appProduct), nil
}

// appHubs is the application's hub profiles, or why they could not be read.
// Both empty when the application has no profiles file.
func (m Machine) appHubs() ([]HubProfile, string) {
	profile, err := m.appProfile()
	if err != nil {
		return nil, "the application's profile could not be located: " + err.Error()
	}

	path := filepath.Join(profile, appProfilesFile)
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// The application writes the file when the first hub is added or an
		// existing hub address is adopted; before that, or on a machine where
		// it never ran, there are no profiles to report.
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("%s could not be read: %s", path, err)
	}

	var stored struct {
		Profiles []HubProfile `json:"profiles"`
	}
	if err := json.Unmarshal(content, &stored); err != nil {
		return nil, fmt.Sprintf("%s could not be parsed: %s", path, err)
	}

	return stored.Profiles, ""
}
