package doctor

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Carrying a Homebrew daemon's settings into its environment file.
//
// Formulae before the env file carried a daemon's settings in their `service`
// block, edited by hand in the tap checkout, and `brew services` wrote them into
// the plist it loads. The formulae now run `serve --env-file` and carry none, so
// the next restart regenerates that plist without them — a node with no project
// directory, a hub with no origins. So before an update moves a Homebrew daemon,
// the DISTRIBUTED_* settings its loaded plist still carries are copied into the
// file the new service reads, and a setting the file already makes is left as
// the file says it. Rerun, it finds nothing left to copy.
//
// `update` carries it before every Homebrew move. A formula moved by a plain
// `brew upgrade` has not restarted yet, so `check` reports the same settings as
// a finding while the plist still holds them, and `fix` carries them.

// brewMigration names this migration where an update reports it.
const brewMigration = "homebrew.env-file"

// brewCarry is what a Homebrew daemon's loaded service carries and its
// environment file does not.
type brewCarry struct {
	Plist    string
	EnvPath  string
	Settings map[string]string
}

// names is the settings to carry, sorted, for a sentence.
func (c brewCarry) names() []string {
	names := make([]string, 0, len(c.Settings))
	for name := range c.Settings {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// brewPlist is where `brew services` puts the plist it loads for a daemon.
func (m Machine) brewPlist(daemon setup.Daemon) (string, error) {
	home, err := m.home()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, "Library", "LaunchAgents", "homebrew.mxcl."+daemon.Unit+".plist"), nil
}

// brewPending is what carrying would copy. No plist is nothing: a service never
// started has nothing loaded to lose.
//
// A service started under sudo is a LaunchDaemon, read from nowhere this
// migration writes: the env file is the operator's, and `setup` refuses the
// system scope on a Mac. It is named rather than passed over, because moving it
// would drop its settings just the same.
func (m Machine) brewPending(daemon setup.Daemon) (brewCarry, error) {
	system := m.path("Library", "LaunchDaemons", "homebrew.mxcl."+daemon.Unit+".plist")
	if exists(system) {
		return brewCarry{}, fmt.Errorf("%s is a service started under sudo, which reads no environment file;"+
			" run `sudo brew services stop %s`, then `brew services start %s` as yourself", system, daemon.Unit, daemon.Unit)
	}

	plist, err := m.brewPlist(daemon)
	if err != nil {
		return brewCarry{}, err
	}
	envPath, err := m.Host.EnvPath(daemon, setup.User)
	if err != nil {
		return brewCarry{}, fmt.Errorf("find the %s environment file: %w", daemon.Unit, err)
	}
	carry := brewCarry{Plist: plist, EnvPath: envPath, Settings: map[string]string{}}

	loaded, err := plistEnvironment(plist)
	if err != nil {
		return brewCarry{}, err
	}
	present, err := setup.ReadEnv(envPath)
	if err != nil {
		return brewCarry{}, fmt.Errorf("read %s: %w", envPath, err)
	}

	for name, value := range loaded {
		// An empty value is left behind: MergeEnv reads it as a removal, and
		// the daemons read it as unset.
		if !strings.HasPrefix(name, "DISTRIBUTED_") || value == "" {
			continue
		}
		if _, set := present[name]; set {
			continue
		}
		carry.Settings[name] = value
	}

	return carry, nil
}

// brewPreview is what the plan says carrying will do, ahead of the upgrade line
// it follows: nothing when there is nothing to carry, and the reason it will
// fail when the plist or the file cannot be read, since carrying reads them
// again and stops the step there.
func (m Machine) brewPreview(daemon setup.Daemon) string {
	carry, err := m.brewPending(daemon)
	if err != nil {
		return fmt.Sprintf("; first %s, which cannot run: %s", brewMigration, err)
	}
	if len(carry.Settings) == 0 {
		return ""
	}

	return fmt.Sprintf("; first %s copies %s from %s into %s",
		brewMigration, strings.Join(carry.names(), ", "), carry.Plist, carry.EnvPath)
}

// carryBrewSettings copies what brewPending finds and checks it arrived, and
// says what it copied — nothing when there was nothing to copy.
func (m Machine) carryBrewSettings(daemon setup.Daemon) (string, error) {
	carry, err := m.brewPending(daemon)
	if err != nil {
		return "", err
	}
	if len(carry.Settings) == 0 {
		return "", nil
	}

	if err := setup.MergeEnv(carry.EnvPath, carry.Settings); err != nil {
		return "", fmt.Errorf("%s: %w", brewMigration, err)
	}

	written, err := setup.ReadEnv(carry.EnvPath)
	if err != nil {
		return "", fmt.Errorf("%s: read %s back: %w", brewMigration, carry.EnvPath, err)
	}
	for name, value := range carry.Settings {
		if written[name] != value {
			return "", fmt.Errorf("%s: %s does not say %s=%s after writing it", brewMigration, carry.EnvPath, name, value)
		}
	}

	return fmt.Sprintf("%s: copied %s from %s into %s",
		brewMigration, strings.Join(carry.names(), ", "), carry.Plist, carry.EnvPath), nil
}

// plistNode is one element of an XML property list, which is all a plist is to
// encoding/xml: a <dict> of alternating <key> and value elements.
type plistNode struct {
	XMLName xml.Name
	Text    string      `xml:",chardata"`
	Nodes   []plistNode `xml:",any"`
}

// plistEnvironment is the EnvironmentVariables dictionary of the plist at path.
// A plist that is not there is no environment.
func plistEnvironment(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var plist plistNode
	if err := xml.Unmarshal(raw, &plist); err != nil {
		return nil, fmt.Errorf("read %s as an XML property list: %w", path, err)
	}
	if plist.XMLName.Local != "plist" || len(plist.Nodes) != 1 || plist.Nodes[0].XMLName.Local != "dict" {
		return nil, fmt.Errorf("%s is not a property list holding one dictionary", path)
	}

	env := map[string]string{}
	variables, found := dictValue(plist.Nodes[0], "EnvironmentVariables")
	if !found {
		return env, nil
	}
	if variables.XMLName.Local != "dict" {
		return nil, fmt.Errorf("%s: EnvironmentVariables is a <%s>, not a <dict>", path, variables.XMLName.Local)
	}
	if len(variables.Nodes)%2 != 0 {
		return nil, fmt.Errorf("%s: EnvironmentVariables holds %d elements, not <key> and <string> pairs",
			path, len(variables.Nodes))
	}
	for i := 0; i < len(variables.Nodes); i += 2 {
		key, value := variables.Nodes[i], variables.Nodes[i+1]
		if key.XMLName.Local != "key" {
			return nil, fmt.Errorf("%s: EnvironmentVariables holds a <%s> where a <key> belongs", path, key.XMLName.Local)
		}
		if value.XMLName.Local != "string" {
			return nil, fmt.Errorf("%s: EnvironmentVariables gives %s a <%s> where a <string> belongs",
				path, key.Text, value.XMLName.Local)
		}
		env[key.Text] = value.Text
	}

	return env, nil
}

// dictValue is the value a <dict> gives a key.
func dictValue(dict plistNode, key string) (plistNode, bool) {
	for i := 0; i+1 < len(dict.Nodes); i += 2 {
		if dict.Nodes[i].XMLName.Local == "key" && dict.Nodes[i].Text == key {
			return dict.Nodes[i+1], true
		}
	}

	return plistNode{}, false
}

// brewChecks is the same migration seen by `check`: a Homebrew daemon whose
// loaded plist holds settings its env file does not, which the next restart of
// the service drops. Nothing when there is nothing to carry.
func brewChecks(m Machine, installation Installation) []Result {
	daemon, found := daemons[installation.Component]
	if !found || installation.Owner != Homebrew {
		return nil
	}
	check := string(installation.Component) + "." + brewMigration
	expected := "the service's settings are in the environment file it reads with --env-file"

	carry, err := m.brewPending(daemon)
	if err != nil {
		return []Result{fail(installation.Component, check,
			"the settings the Homebrew service carries could not be compared with its environment file: "+err.Error(),
			expected, nil)}
	}
	if len(carry.Settings) == 0 {
		return nil
	}

	return []Result{fail(installation.Component, check,
		fmt.Sprintf("%s sets %s, which %s does not; the next restart of the service drops them",
			carry.Plist, strings.Join(carry.names(), ", "), carry.EnvPath),
		expected,
		&Repair{
			What:   "copy the settings into the environment file, keeping any it already makes",
			Remedy: CarryBrewEnv,
		})}
}
