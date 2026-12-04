package doctor

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Component is one of the things this product installs on a machine.
//
// Four, and every one of them is optional. The four ways this product is
// actually deployed — a node on its own, a hub on its own, an operator's laptop
// with the app on it, and one machine running the lot — differ only in which of
// these are present, so discovery assumes nothing and absence is an answer
// rather than an error.
type Component string

const (
	// Node is the node daemon.
	Node Component = "node"

	// Hubd is the hub daemon.
	Hubd Component = "hubd"

	// App is the desktop application.
	App Component = "app"

	// Doctor is this program, which is installed and versioned like everything
	// else here and is therefore one of the things that can be out of step.
	//
	// It is discovered rather than reported from this process's own build. The
	// question is "what is installed on this machine", and an operator running a
	// doctor they untarred somewhere is not asking about that copy — they are
	// asking about the one their packages put there, which is the one that will
	// still be here tomorrow.
	Doctor Component = "doctor"

	// ClaudeDesktop is distributed-claude-desktop, which lists the hub's
	// topics as SSH hosts in Claude Desktop. Optional, macOS only, and
	// installed on its own rather than by `install` (ADR 0061).
	ClaudeDesktop Component = "claude-desktop"

	// Machine-wide findings that are about the installation as a whole rather
	// than about one part of it — a version skew between two components is the
	// case that exists today.
	Install Component = "install"
)

// componentName is what a component is called in a sentence and in the
// report's first column: the hub, not hubd, because that is what the operator
// installed.
func componentName(component Component) string {
	switch component {
	case Hubd:
		return "hub"
	case Install:
		return "all"
	case Node, App, Doctor, ClaudeDesktop:
	}

	return string(component)
}

// Owner is what put a component on this machine, and therefore what may take it
// off again.
//
// The doctor asks because an updater that overwrites a Homebrew-managed or
// dpkg-managed binary in place leaves the package manager describing a file
// that is no longer what it says. Knowing the owner is what makes an upgrade an
// instruction to that owner rather than a write.
type Owner string

const (
	// Deb is a file dpkg knows it put there.
	Deb Owner = "deb"

	// Homebrew is a file under a Homebrew Cellar, reached through the symlink
	// in Homebrew's bin.
	Homebrew Owner = "homebrew"

	// Container is this process running inside a container image, where the way
	// to change what is installed is to change the image.
	Container Owner = "container"

	// Docker is a container on this machine's Docker that the doctor
	// started, by its label (containers.go). Updated by recreating it from
	// the release's image.
	Docker Owner = "docker"

	// Unmanaged is a file nothing on this machine claims: a release tarball
	// unpacked onto the PATH, a binary built from a checkout, something copied
	// in by hand. Reported as it is rather than guessed at — the three are
	// indistinguishable from the filesystem, and they differ in what an
	// operator may safely do about them.
	Unmanaged Owner = "unmanaged"
)

// Installation is one component as it is on this machine.
type Installation struct {
	// Component is which one.
	Component Component `json:"component"`

	// Present is whether it is installed here at all. Everything below is
	// meaningless when it is false, and false is the ordinary answer for at
	// least two of the four on any real machine.
	Present bool `json:"present"`

	// Path is the binary, or the application bundle.
	Path string `json:"path,omitempty"`

	// Version is what it says it is, asked of the artifact itself rather than
	// of the package manager: the two disagree exactly when something was
	// installed outside the package manager, which is a thing worth seeing.
	Version string `json:"version,omitempty"`

	// VersionTrouble is why Version is empty, when it could not be asked.
	VersionTrouble string `json:"versionTrouble,omitempty"`

	// Owner is what installed it.
	Owner Owner `json:"owner"`

	// Package is the name the owner knows it by, when the owner has one.
	Package string `json:"package,omitempty"`

	// Service is the unit that runs it, for the two components that are
	// daemons. Nil for the app, and for a daemon on a machine with no systemd.
	Service *Service `json:"service,omitempty"`

	// Hubs are the desktop application's hub profiles, read out of
	// profiles.json in its Electron profile. Empty for the daemons, and for an
	// application with no profiles file.
	Hubs []HubProfile `json:"hubs,omitempty"`

	// HubTrouble is why Hubs is empty when the profiles file exists and could
	// not be read or parsed.
	HubTrouble string `json:"hubTrouble,omitempty"`

	// Runtime is what the daemon said about itself when it was asked, for the
	// two components that are daemons. Nil when nobody asked: no scope is
	// turned on, or the question needed root this run did not have.
	Runtime *Runtime `json:"runtime,omitempty"`
}

// Runtime is a running daemon's own word about itself, as distinct from what is
// installed: the binary on disk can be newer than the process that opened it.
type Runtime struct {
	// Running is whether it answered at all.
	Running bool `json:"running"`

	// Version is the build the running process says it is.
	Version string `json:"version,omitempty"`

	// Address is where the hub answered.
	Address string `json:"address,omitempty"`

	// Connected is whether the node is connected to its hub.
	Connected bool `json:"connected,omitempty"`
}

// Service is what the machine's service manager has been told about a daemon.
type Service struct {
	// Installed is the scopes with a unit file on disk. On a Debian machine
	// this is always both — the package ships both units and enables neither,
	// because which one a machine wants is not a package's decision — so it
	// settles nothing on its own and is here as evidence.
	Installed []setup.Scope `json:"installed"`

	// TurnedOn is the scopes where the unit has been enabled or is running.
	// This is the one that matters: it is the daemon doing the work, as
	// distinct from the unit file lying beside it that nobody started.
	TurnedOn []setup.Scope `json:"turnedOn"`

	// Active is the single scope whose configuration is the one in effect.
	// Empty when nothing is turned on, and equally empty when both are — the
	// case the whole of this is here to catch, where picking one would mean
	// reading a file the running daemon does not read.
	Active setup.Scope `json:"active,omitempty"`

	// EnvPath is the environment file the active scope's unit reads. Empty
	// when there is no active scope to read one.
	EnvPath string `json:"envPath,omitempty"`

	// Env is what that file currently sets, with secrets replaced — see
	// redacted. Only the file's own settings: what the unit sets with its own
	// Environment= lines, and what the daemon defaults to, are not here and are
	// not pretended to be.
	Env map[string]string `json:"env,omitempty"`

	// EnvTrouble is why Env is empty when the file could not be read.
	EnvTrouble string `json:"envTrouble,omitempty"`

	// Elsewhere is the environment files in the scopes that are *not* active
	// and that nevertheless set something. Configuration nobody reads is the
	// single most confusing state this product gets into: it looks exactly like
	// configuration, and editing it changes nothing at all.
	Elsewhere []Stray `json:"elsewhere,omitempty"`
}

// Stray is an environment file in a scope that is not the active one, setting
// things nothing reads.
//
// The names it sets and not their values. A value here is by definition not
// read by any running daemon, so printing it helps nobody — and one of them is
// an enrolment token, which is a secret that would then be in every `--json`
// capture and every pasted terminal.
type Stray struct {
	Scope setup.Scope `json:"scope"`
	Path  string      `json:"path"`
	Names []string    `json:"names"`
}

// secretNames are the settings whose values never leave this process.
//
// Matched by substring on the name rather than listed exactly, because the list
// that matters is the one that will exist later: a setting added to either
// daemon's environment file with `TOKEN` in its name is a setting this redacts
// on the day it is added, with nobody having had to remember to come here.
var secretNames = []string{"TOKEN", "SECRET", "PASSWORD", "CREDENTIAL", "KEY"}

// notSecret is what the substring rule catches and should not.
//
// A rule that matches by shape will match something shaped like a secret that
// is not one, and this is that list. `DISTRIBUTED_CREDENTIALS` is a path to the
// node's credential file rather than the credential — it contains "CREDENTIAL",
// and redacting it replaced the path the node's own checks then tried to open,
// which reported a node with a credential as never having been claimed and
// printed "(set)" where a filename should be.
//
// Exact names, not shapes. A second rule of shapes to defeat the first would
// have the same failure again.
var notSecret = map[string]bool{
	"DISTRIBUTED_CREDENTIALS": true,
}

// redacted is an environment file's settings with the secrets taken out.
//
// The name is kept and the value replaced, because the two facts an operator
// needs about a secret setting are both about whether it is there: an enrolment
// token left set after a node is enrolled is what makes a forgotten node
// re-appear, and that is worth a finding. What it is is worth nothing to
// anybody reading a diagnosis.
func redacted(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for name, value := range env {
		if secret(name) && value != "" {
			out[name] = "(set)"

			continue
		}
		out[name] = value
	}

	return out
}

// secret is whether a setting's value is one.
func secret(name string) bool {
	upper := strings.ToUpper(name)
	if notSecret[upper] {
		return false
	}

	for _, part := range secretNames {
		if strings.Contains(upper, part) {
			return true
		}
	}

	return false
}

// scopesWithNoDaemon is the scopes whose environment file nothing reads.
//
// Empty when both units are on: each file is read by its own daemon there, and
// that machine's finding is the scope check's, not this one's.
func scopesWithNoDaemon(service *Service) []setup.Scope {
	if len(service.TurnedOn) > 1 {
		return nil
	}

	var scopes []setup.Scope
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		if scope != service.Active {
			scopes = append(scopes, scope)
		}
	}

	return scopes
}

// daemons pairs the two components that are daemons with the setup package's
// idea of them, which is where their unit and environment names are written
// down.
var daemons = map[Component]setup.Daemon{
	Node: setup.Node,
	Hubd: setup.Hub,
}

// Discover is what is installed on this machine.
//
// It never fails on a component being absent, and it never fails on a component
// being unreadable either: a discovery that returned an error for a daemon
// running as another user would be a discovery that stops at the first
// interesting machine. What it could not find out is recorded in the
// Installation and turns into a finding later, where it can be read.
func Discover(ctx context.Context, m Machine) ([]Installation, error) {
	var found []Installation

	for _, component := range []Component{Node, Hubd} {
		installation, err := discoverDaemon(ctx, m, component)
		if err != nil {
			return nil, err
		}

		found = append(found, installation)
	}

	return append(found,
		m.discoverBinary(ctx, Doctor, "distributed-doctor"),
		discoverApp(ctx, m),
		discoverClaudeDesktop(ctx, m)), nil
}

// discoverDaemon is one of the two daemons: where its binary is, what version
// it says it is, who put it there, and what the service manager has been told.
func discoverDaemon(ctx context.Context, m Machine, component Component) (Installation, error) {
	daemon := daemons[component]

	installation := m.discoverBinary(ctx, component, daemon.Unit)
	if !installation.Present {
		return installation, nil
	}

	service, err := m.service(ctx, daemon)
	if err != nil {
		return Installation{}, err
	}
	installation.Service = service

	return installation, nil
}

// discoverBinary is the half of discovery that is the same for everything with
// a command-line binary on this machine: where it is, what it says it is, and
// who put it there.
//
// The doctor uses it on its own. It has no unit in either scope and nothing to
// enable, so it has no Service — and a Service filled in with two empty scopes
// would read as "the questions were asked and everything was off" rather than
// as "there is nothing here to ask about".
func (m Machine) discoverBinary(ctx context.Context, component Component, name string) Installation {
	installation := Installation{Component: component}

	path, ok := m.locate(name)
	if !ok {
		return installation
	}

	installation.Present = true
	installation.Path = path
	installation.Owner, installation.Package = m.owner(ctx, path)

	version, err := m.run(ctx, path, "--version")
	if err != nil {
		// The binary is there and would not say what it is. That is a finding
		// rather than a discovery failure — a node built for another
		// architecture, or one whose dynamic loader is missing, looks exactly
		// like this — so it is carried through to be reported.
		installation.VersionTrouble = strings.TrimSpace(version)
		if installation.VersionTrouble == "" {
			installation.VersionTrouble = err.Error()
		}

		return installation
	}

	installation.Version = strings.TrimSpace(version)

	return installation
}

// locate finds a component's binary.
//
// The PATH first, because that is the copy an operator's own commands reach and
// the one whose version they would be told if they asked. The packaged
// locations after it, so a doctor run by somebody whose PATH does not have the
// daemon on it still finds the daemon this machine is running — which is the
// ordinary case for a system-scope install, where the operator never types the
// daemon's name at all.
func (m Machine) locate(name string) (string, bool) {
	if path, err := m.look(name); err == nil {
		return path, true
	}

	for _, candidate := range m.candidates(name) {
		if exists(candidate) {
			return candidate, true
		}
	}

	return "", false
}

// candidates is where a daemon's binary is looked for when it is not on the
// PATH: what the .deb writes, what an untarred release usually goes to, and
// both Homebrew prefixes.
func (m Machine) candidates(name string) []string {
	return []string{
		m.path("usr", "bin", name),
		m.path("usr", "local", "bin", name),
		m.path("opt", "homebrew", "bin", name),
		m.path("home", "linuxbrew", ".linuxbrew", "bin", name),
	}
}

// owner is what put a file on this machine.
//
// Asked in the order the answers are certain in. A container is asked first
// because inside one the other two answers are true and useless — a .deb
// installed into an image is still not something an operator upgrades with
// dpkg, they rebuild the image — and dpkg before Homebrew because dpkg answers
// about the exact path while the Homebrew test is a shape.
func (m Machine) owner(ctx context.Context, path string) (Owner, string) {
	if m.inContainer() {
		return Container, ""
	}

	if name, ok := m.dpkgOwns(ctx, path); ok {
		return Deb, name
	}

	if name, ok := homebrewOwns(path); ok {
		return Homebrew, name
	}

	if name, ok := m.caskOwns(path); ok {
		return Homebrew, name
	}

	return Unmanaged, ""
}

// caskOwns is whether an application bundle was installed by Homebrew's cask.
//
// A cask copies the bundle into /Applications, so the bundle's own path says
// nothing — the same path a person drags to. What a cask leaves behind is its
// Caskroom directory, and that is what is looked for. The cask's name is the
// product's, `distributed`, as packaging/homebrew/cask.sh renders it.
func (m Machine) caskOwns(path string) (string, bool) {
	if !strings.HasSuffix(path, ".app") {
		return "", false
	}

	for _, caskroom := range []string{
		m.path("opt", "homebrew", "Caskroom", appCask),
		m.path("usr", "local", "Caskroom", appCask),
	} {
		if exists(caskroom) {
			return appCask, true
		}
	}

	return "", false
}

// inContainer is whether this process is inside a container image.
//
// Both files, because one runtime writes each: Docker writes /.dockerenv and
// Podman writes /run/.containerenv. Neither is a standard and there is no
// standard to prefer; between them they cover what this product is packaged
// for, and a container this misses is reported as unmanaged, which is the safe
// wrong answer — it refuses to upgrade rather than upgrading something it
// should not.
func (m Machine) inContainer() bool {
	return exists(m.path(".dockerenv")) || exists(m.path("run", ".containerenv"))
}

// dpkgOwns asks dpkg which package a path came from.
//
// `dpkg -S` is the question and its exit status is the answer: 0 with a line
// like `distributed-node: /usr/bin/distributed-node`, or 1 and a sentence about
// no path found. Anything else — dpkg not installed at all, which is every
// machine that is not Debian — is "not a .deb", which is true.
func (m Machine) dpkgOwns(ctx context.Context, path string) (string, bool) {
	said, err := m.run(ctx, "dpkg", "-S", path)
	if err != nil {
		return "", false
	}

	name, _, ok := strings.Cut(said, ":")
	if !ok || name == "" {
		return "", false
	}

	return name, true
}

// homebrewOwns is whether a path is a file Homebrew installed.
//
// Recognised by shape rather than by asking `brew`, and the shape is reliable:
// Homebrew installs into a Cellar and symlinks into its bin, so every file it
// owns has `/Cellar/<formula>/<version>/` in its resolved path. Asking `brew`
// instead would mean running Ruby to learn something already written in the
// path, on a machine where `brew` may not be on this process's PATH even though
// it installed the file.
func homebrewOwns(path string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		// The disk may have changed since discovery. An unresolved path is not
		// evidence that Homebrew owns the file, even if it names a Cellar.
		return "", false
	}

	parts := strings.Split(filepath.ToSlash(resolved), "/")
	for i, part := range parts {
		if part == "Cellar" && i+1 < len(parts) {
			return parts[i+1], true
		}
	}

	return "", false
}

// service is what the machine's service manager has been told about a daemon.
//
// Nil on a machine with no systemd rather than an empty Service: macOS runs
// these under launchd through Homebrew's services, which has no scopes and
// answers none of the questions below, and an empty struct would read as "the
// questions were asked and everything was off".
func (m Machine) service(ctx context.Context, daemon setup.Daemon) (*Service, error) {
	if !m.Host.Systemd() {
		return nil, nil
	}

	installed, err := m.Host.Installed(daemon)
	if err != nil {
		return nil, fmt.Errorf("look for %s unit files: %w", daemon.Unit, err)
	}

	on, err := m.Host.TurnedOn(ctx, daemon)
	if err != nil {
		return nil, fmt.Errorf("ask whether %s is turned on: %w", daemon.Unit, err)
	}

	service := &Service{Installed: installed, TurnedOn: on}

	// One scope on is the one doing the work. None and both are both "no
	// active scope", for opposite reasons, and both are findings the checks
	// make separately — nothing here picks a scope to get on with the job,
	// because picking is the failure this whole thing exists to prevent.
	if len(on) == 1 {
		service.Active = on[0]

		path, err := m.Host.EnvPath(daemon, service.Active)
		if err != nil {
			return nil, fmt.Errorf("find the %s environment file: %w", daemon.Unit, err)
		}
		service.EnvPath = path

		env, err := setup.ReadEnv(path)
		if err != nil {
			service.EnvTrouble = err.Error()
		} else {
			service.Env = redacted(env)
		}
	}

	// Every scope that is not the active one, and that sets something anyway.
	//
	// Not asked at all when both scopes are on. There is no active scope then,
	// so every file would be recorded here — and this field means "a file no
	// daemon reads", while on that machine both files are being read, by one
	// daemon each. Left to the check to filter, `check --json` would still carry
	// the false claim.
	for _, scope := range scopesWithNoDaemon(service) {
		path, err := m.Host.EnvPath(daemon, scope)
		if err != nil {
			// No home directory is not a reason to fail: it makes the user
			// scope unaskable, and the system scope is the one that does not
			// need one.
			continue
		}

		env, err := setup.ReadEnv(path)
		if err != nil || len(env) == 0 {
			continue
		}

		names := make([]string, 0, len(env))
		for name := range env {
			names = append(names, name)
		}
		sort.Strings(names)

		service.Elsewhere = append(service.Elsewhere, Stray{Scope: scope, Path: path, Names: names})
	}

	return service, nil
}

// Reinstall is what an operator would type to put this component back, through
// whatever owns it.
//
// Through the owner and never around it: writing over a file dpkg or Homebrew
// installed leaves the package manager describing something that is no longer
// what it says. For the two owners that are not package managers there is no
// command to give, and a sentence is the honest answer rather than a plausible
// line that would do the wrong thing.
func (i Installation) Reinstall() string {
	switch i.Owner {
	case Deb:
		return "sudo apt install --reinstall " + i.Package
	case Homebrew:
		return "brew reinstall " + i.Package
	case Container:
		return "pull the image again and recreate the container; nothing on this machine owns this file"
	case Unmanaged:
	}

	return "unpack the release for this version again over " + i.Path
}

// OwnerNeedsPrivilege is whether putting this component back has to be run as
// root, which is a fact about its owner rather than about the finding.
//
// dpkg needs it and Homebrew refuses it — `brew` under sudo is an error, not an
// inconvenience. An unmanaged file needs whatever its directory needs, and
// /usr/bin is the ordinary place a release tarball is unpacked to, so it is
// reported as needing privilege rather than as not.
func (i Installation) OwnerNeedsPrivilege() bool {
	switch i.Owner {
	case Homebrew, Container:
		return false
	case Deb, Unmanaged:
	}

	return true
}
