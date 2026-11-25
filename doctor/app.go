package doctor

import (
	"context"
	"path/filepath"
	"strings"
)

// Finding the desktop application.
//
// It is unlike the two daemons in every way that matters here. It has no unit
// and no environment file: it loads its own bundled origin, and the hubs it
// talks to are profiles the operator added, kept in profiles.json inside the
// Electron profile. So discovery answers three questions here — is it here,
// which version, who installed it — and the fourth, which hubs it points at,
// in appstorage.go, where that file is read.
//
// The names below are `app/package.json`'s and have to stay in step with it:
// `productName` is the directory and the bundle, `executableName` is the binary
// and the Debian package.

const (
	// appProduct is electron-builder's productName: the .app bundle on macOS
	// and the /opt directory on Linux.
	appProduct = "Distributed"

	// appExecutable is electron-builder's executableName: the binary inside
	// that directory, the symlink in /usr/bin, and the .deb's own name.
	appExecutable = "distributed-app"

	// appCask is the Homebrew cask's name, which packaging/homebrew/cask.sh
	// renders and the tap installs the app under.
	appCask = "distributed"
)

// discoverApp is the desktop application on this machine.
func discoverApp(ctx context.Context, m Machine) Installation {
	installation := Installation{Component: App}

	path, ok := m.locateApp()
	if !ok {
		return installation
	}

	installation.Present = true
	installation.Path = path
	installation.Owner, installation.Package = m.owner(ctx, path)
	installation.Version, installation.VersionTrouble = m.appVersion(ctx, installation)
	installation.Hubs, installation.HubTrouble = m.appHubs()

	return installation
}

// locateApp is where the packaged application lands on each platform.
//
// The macOS bundle first and unconditionally: a Mac has no /opt/Distributed and
// a Linux machine has no /Applications, so looking in both costs one stat and
// removes a platform branch that would otherwise have to be tested on a machine
// the suite cannot be.
func (m Machine) locateApp() (string, bool) {
	for _, candidate := range []string{
		m.path("Applications", appProduct+".app"),
		m.path("opt", appProduct, appExecutable),
	} {
		if exists(candidate) {
			return candidate, true
		}
	}

	// The symlink the .deb puts on the PATH, for an installation that put the
	// application somewhere else.
	if path, err := m.look(appExecutable); err == nil {
		return path, true
	}

	return "", false
}

// appVersion asks the application what version it is.
//
// Neither way is this package's invention and neither is a guess: on macOS the
// bundle's own Info.plist holds it and `defaults` is how a Mac reads one, and
// on Debian the package manager that installed it holds it. An application
// installed some third way has no version to read — the number lives inside an
// asar archive, and unpacking one to print a string is not something this
// should do — so it says so rather than reporting nothing and looking fine.
func (m Machine) appVersion(ctx context.Context, installation Installation) (string, string) {
	if strings.HasSuffix(installation.Path, ".app") {
		plist := filepath.Join(installation.Path, "Contents", "Info")

		said, err := m.run(ctx, "defaults", "read", plist, "CFBundleShortVersionString")
		if err != nil {
			return "", "reading " + plist + ": " + said
		}

		return strings.TrimSpace(said), ""
	}

	if installation.Owner == Deb && installation.Package != "" {
		said, err := m.run(ctx, "dpkg-query", "-W", "-f=${Version}", installation.Package)
		if err != nil {
			return "", "asking dpkg about " + installation.Package + ": " + said
		}

		return strings.TrimSpace(said), ""
	}

	return "", "the application's version is inside its asar archive, and nothing on this machine holds it separately"
}
