package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v4"
)

// The hub's schema, as a list of steps rather than a shape.
//
// An ordered list, appended to and never edited, and PRAGMA user_version as the
// count of how many of them a file has had. Nothing here is generated and
// nothing is reversible. A migration that turns out to be wrong is followed by
// another migration, because the only database that matters is one that already
// exists on somebody's machine.
//
// The first step is the baseline: the whole schema at once. The baseline marks
// its databases with PRAGMA application_id, so a file these migrations did not
// create is recognized and refused instead of being run on; it needs a fresh
// database (IDL 0104).

// ErrSchema is a database this hub cannot bring up to date.
//
// The case that has to be loud is a file written by a hub that knew more than
// this one, or by another program with a different schema. Tables it does not
// know about are invisible to it, so a hub let loose on such a file would run
// happily and quietly write a state nothing can make sense of — which is data
// loss that looks like it worked.
var ErrSchema = errors.New("schema")

// ApplicationID marks a database written by this hub's migrations. It is
// "DSBX" read as a big-endian 32-bit integer.
const ApplicationID = 0x44534258

// migration is one step. It is never edited once it has shipped.
type migration struct {
	// name says what it does, in the imperative. Reported when it is the one
	// that failed.
	name string
	// up is the statements, run as one transaction.
	up string
	// goUp runs after up in the same transaction, for a step SQL cannot
	// express. Nil for most steps.
	goUp func(context.Context, *sql.Tx) error
}

// migrations is data rather than state: it is written once, here, and only ever
// read.
var migrations = []migration{
	{
		name: "create the baseline schema",
		up: `
PRAGMA application_id = 1146307160;

-- One operator, so one row: a second password would be a second account.
CREATE TABLE operator (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  password_hash TEXT NOT NULL,
  created_at    TEXT NOT NULL
);

CREATE TABLE operator_sessions (
  token_hash TEXT PRIMARY KEY,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);

-- A token is bounded twice over: it stops working at expires_at, and after
-- uses_allowed nodes have taken it.
CREATE TABLE enrollment_tokens (
  token_hash   TEXT PRIMARY KEY,
  created_at   TEXT NOT NULL,
  expires_at   TEXT NOT NULL,
  uses_allowed INTEGER NOT NULL,
  uses         INTEGER NOT NULL DEFAULT 0,
  last_used_at TEXT
);

CREATE TABLE nodes (
  id                         TEXT PRIMARY KEY,
  name                       TEXT NOT NULL,
  display_name               TEXT NOT NULL DEFAULT '',
  platform                   TEXT NOT NULL,
  version                    TEXT NOT NULL,
  project_dir                TEXT NOT NULL,
  home                       TEXT NOT NULL DEFAULT '',
  can_checkout               INTEGER NOT NULL,
  credential_hash            TEXT NOT NULL UNIQUE,
  enrolled_at                TEXT NOT NULL,
  last_seen_at               TEXT NOT NULL,
  sandbox_log_root           TEXT NOT NULL DEFAULT '',
  sandbox_diagnostics_root   TEXT NOT NULL DEFAULT '',
  sandbox_host_reserve_bytes INTEGER NOT NULL DEFAULT 5368709120 CHECK (sandbox_host_reserve_bytes >= 0)
);

CREATE TABLE node_icons (
  node_id    TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
  icon       TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

-- Cleanup a node owes after a topic deletion it could not finish.
CREATE TABLE node_alerts (
  id              TEXT PRIMARY KEY,
  node_id         TEXT NOT NULL,
  topic_id        TEXT NOT NULL,
  kind            TEXT NOT NULL,
  leftovers       TEXT NOT NULL DEFAULT '',
  last_error      TEXT NOT NULL DEFAULT '',
  last_tried_at   TEXT NOT NULL DEFAULT '',
  attempts        INTEGER NOT NULL DEFAULT 0,
  acknowledged_at TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL
);
CREATE INDEX node_alerts_by_node ON node_alerts(node_id);

-- Linked GitHub accounts. The token is stored sealed, not hashed: it is
-- something the hub presents rather than compares.
CREATE TABLE github (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  token     TEXT NOT NULL,
  login     TEXT NOT NULL,
  linked_at TEXT NOT NULL,
  kind      TEXT NOT NULL CHECK (kind IN ('pat', 'oauth')),
  name      TEXT NOT NULL,
  revision  INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1)
);
CREATE UNIQUE INDEX github_oauth_account ON github(login) WHERE kind = 'oauth';

CREATE TABLE gitlab (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  name       TEXT NOT NULL,
  instance   TEXT NOT NULL,
  account_id INTEGER NOT NULL CHECK (account_id > 0),
  login      TEXT NOT NULL,
  token      TEXT NOT NULL,
  linked_at  TEXT NOT NULL,
  revision   INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0)
);

CREATE TABLE google_connection (
  id                 INTEGER PRIMARY KEY CHECK (id = 1),
  client_id          TEXT NOT NULL DEFAULT '',
  client_secret      TEXT NOT NULL DEFAULT '',
  subject            TEXT NOT NULL DEFAULT '',
  email              TEXT NOT NULL DEFAULT '',
  refresh_token      TEXT NOT NULL DEFAULT '',
  reauthenticate     INTEGER NOT NULL DEFAULT 0 CHECK (reauthenticate IN (0, 1)),
  last_check_at      TEXT NOT NULL DEFAULT '',
  last_check_account TEXT NOT NULL DEFAULT '',
  last_check_stage   TEXT NOT NULL DEFAULT '',
  last_check_error   TEXT NOT NULL DEFAULT '',
  revision           INTEGER NOT NULL DEFAULT 0,
  updated_at         TEXT NOT NULL DEFAULT ''
);
INSERT INTO google_connection (id) VALUES (1);

CREATE TABLE registry_credentials (
  host     TEXT PRIMARY KEY,
  username TEXT NOT NULL,
  token    TEXT NOT NULL
);

-- The hub's last observation of its configuration file next to the one it accepted.
CREATE TABLE hub_configuration (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  accepted_json TEXT NOT NULL,
  desired_json  TEXT NOT NULL,
  observed_at   TEXT NOT NULL
);
INSERT INTO hub_configuration VALUES (1, '', '', '');

CREATE TABLE launch_shells (
  position INTEGER PRIMARY KEY,
  kind     TEXT NOT NULL UNIQUE,
  enabled  INTEGER NOT NULL,
  paths    TEXT NOT NULL,
  args     TEXT NOT NULL
);

CREATE TABLE preview_settings (
  id  INTEGER PRIMARY KEY CHECK (id = 1),
  cap INTEGER NOT NULL CHECK (typeof(cap) = 'integer' AND cap BETWEEN 1048576 AND 536870912)
);

CREATE TABLE relay_settings (
  id           INTEGER PRIMARY KEY CHECK (id = 1),
  rewrite_host INTEGER NOT NULL CHECK (rewrite_host IN (0, 1))
);
INSERT INTO relay_settings (id, rewrite_host) VALUES (1, 0);

CREATE TABLE relay_authorities (
  id                INTEGER PRIMARY KEY CHECK (id = 1),
  host              TEXT NOT NULL,
  relay_certificate TEXT NOT NULL,
  relay_key         TEXT NOT NULL,
  guest_certificate TEXT NOT NULL,
  guest_key         TEXT NOT NULL
);
INSERT INTO relay_authorities VALUES (1, '', '', '', '', '');

-- Present when sandbox instrumentation is on.
CREATE TABLE sandbox_instrumentation (
  id INTEGER PRIMARY KEY CHECK (id = 1)
);

CREATE TABLE sandbox_logging (
  id    INTEGER PRIMARY KEY CHECK (id = 1),
  level TEXT NOT NULL CHECK (level IN ('error', 'warn', 'info', 'debug', 'trace'))
);

CREATE TABLE sandbox_storage_defaults (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  enabled       INTEGER NOT NULL CHECK (enabled IN (0, 1)),
  root_bytes    INTEGER NOT NULL CHECK (root_bytes > 0),
  working_bytes INTEGER NOT NULL CHECK (working_bytes > 0),
  volume_bytes  INTEGER NOT NULL CHECK (volume_bytes > 0)
);
INSERT INTO sandbox_storage_defaults VALUES (1, 1, 8589934592, 34359738368, 8589934592);

CREATE TABLE adhoc_sandbox_config (
  id                 INTEGER PRIMARY KEY CHECK (id = 1),
  yaml               TEXT NOT NULL,
  updated_at         INTEGER NOT NULL,
  runtime_changed_at INTEGER NOT NULL
);

CREATE TABLE network_silence (
  rule TEXT PRIMARY KEY NOT NULL
);

CREATE TABLE mcp_hub_overrides (
  tool  TEXT PRIMARY KEY CHECK (tool <> ''),
  level TEXT NOT NULL CHECK (level IN ('allow', 'approval', 'blocked'))
);

CREATE TABLE ssh_keys (
  id          TEXT PRIMARY KEY NOT NULL,
  label       TEXT NOT NULL,
  algorithm   TEXT NOT NULL,
  fingerprint TEXT NOT NULL UNIQUE,
  public_key  TEXT NOT NULL UNIQUE,
  private_key TEXT NOT NULL CHECK (length(private_key) > 0),
  created_at  TEXT NOT NULL
);

CREATE TABLE ssh_settings (
  id                     INTEGER PRIMARY KEY CHECK (id = 1),
  revision               INTEGER NOT NULL DEFAULT 0 CHECK (typeof(revision) = 'integer' AND revision >= 0),
  authentication_key_id  TEXT REFERENCES ssh_keys(id) ON DELETE RESTRICT,
  signing_key_id         TEXT REFERENCES ssh_keys(id) ON DELETE RESTRICT,
  committer_name         TEXT NOT NULL DEFAULT '',
  committer_email        TEXT NOT NULL DEFAULT '',
  additional_known_hosts TEXT NOT NULL DEFAULT ''
);
INSERT INTO ssh_settings (id) VALUES (1);

-- Saved repositories, identified by provider, instance and upstream id. The
-- namespace follows a repository move; upstream_id is NULL until resolved.
CREATE TABLE projects (
  id          INTEGER PRIMARY KEY,
  provider    TEXT NOT NULL CHECK (provider IN ('github', 'gitlab')),
  instance    TEXT NOT NULL CHECK (instance <> ''),
  namespace   TEXT NOT NULL CHECK (namespace <> ''),
  upstream_id INTEGER CHECK (upstream_id > 0),
  UNIQUE (provider, instance, upstream_id)
);
CREATE INDEX projects_by_namespace ON projects(provider, instance, namespace);
CREATE UNIQUE INDEX projects_unresolved_namespace ON projects(provider, instance, namespace) WHERE upstream_id IS NULL;

CREATE TABLE project_configs (
  project_id         INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
  yaml               TEXT NOT NULL,
  updated_at         INTEGER NOT NULL,
  dockerfile         TEXT NOT NULL DEFAULT '',
  dockerfile_enabled INTEGER NOT NULL DEFAULT 0 CHECK (dockerfile_enabled IN (0, 1)),
  runtime_changed_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE project_credentials (
  project_id INTEGER PRIMARY KEY REFERENCES projects(id),
  token      TEXT NOT NULL,
  login      TEXT NOT NULL DEFAULT '',
  last4      TEXT NOT NULL DEFAULT '',
  can_read   INTEGER NOT NULL DEFAULT 0,
  can_write  INTEGER NOT NULL DEFAULT 0,
  can_pr     INTEGER NOT NULL DEFAULT 0,
  expiry     TEXT NOT NULL DEFAULT '',
  valid      INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  kind       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE project_docker_cache (
  node_id    TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  report     TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (node_id, project_id)
);

CREATE TABLE project_favorites (
  project_id INTEGER PRIMARY KEY REFERENCES projects(id),
  created_at TEXT NOT NULL
);

CREATE TABLE project_icons (
  project_id INTEGER PRIMARY KEY REFERENCES projects(id),
  icon       TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

-- The node a project's last topic was created on.
CREATE TABLE project_nodes (
  project_id INTEGER PRIMARY KEY REFERENCES projects(id),
  node_id    TEXT NOT NULL,
  used_at    TEXT NOT NULL
);

-- A repository move the hub detected, and each node's answer to it.
CREATE TABLE project_moves (
  id          INTEGER PRIMARY KEY,
  project_id  INTEGER NOT NULL,
  provider    TEXT NOT NULL,
  instance    TEXT NOT NULL,
  from_name   TEXT NOT NULL,
  to_name     TEXT NOT NULL,
  upstream_id INTEGER NOT NULL,
  detected_at TEXT NOT NULL,
  moved_at    TEXT,
  source_json TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX project_moves_pending ON project_moves(project_id) WHERE moved_at IS NULL;

CREATE TABLE project_move_nodes (
  move_id INTEGER NOT NULL REFERENCES project_moves(id) ON DELETE CASCADE,
  node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'moved', 'absent', 'kept')),
  PRIMARY KEY (move_id, node_id)
);
CREATE INDEX project_move_nodes_by_node ON project_move_nodes(node_id);

-- Every topic, keyed by its id. The create_* columns hold the request a
-- creation was issued with, so a repeated request answers with the same topic.
CREATE TABLE topics (
  id                        TEXT PRIMARY KEY,
  node_id                   TEXT NOT NULL,
  name                      TEXT NOT NULL,
  name_source               TEXT NOT NULL DEFAULT 'default',
  dir                       TEXT NOT NULL DEFAULT '',
  project_id                INTEGER REFERENCES projects(id),
  created_at                TEXT NOT NULL,
  image_tag                 TEXT NOT NULL DEFAULT '',
  built_commit              TEXT NOT NULL DEFAULT '',
  built_runtime_config_hash TEXT NOT NULL DEFAULT '',
  repository_source_json    TEXT NOT NULL DEFAULT '',
  mcp_enabled               INTEGER NOT NULL DEFAULT 0 CHECK (mcp_enabled IN (0, 1)),
  create_request_id         TEXT NOT NULL DEFAULT '',
  create_node_id            TEXT NOT NULL DEFAULT '',
  create_name               TEXT NOT NULL DEFAULT '',
  create_name_source        TEXT NOT NULL DEFAULT '',
  create_dir                TEXT NOT NULL DEFAULT '',
  create_project_id         INTEGER NOT NULL DEFAULT 0,
  create_vault              TEXT NOT NULL DEFAULT '{"enabled":false,"grants":[]}',
  create_fleet              TEXT NOT NULL DEFAULT '[]',
  create_mcp                TEXT NOT NULL DEFAULT '{"enabled":false,"overrides":{}}'
);
CREATE INDEX topics_by_node ON topics(node_id);
CREATE UNIQUE INDEX topics_by_create_request ON topics(create_request_id) WHERE create_request_id != '';

-- Every topic runs in a sandbox, so each one starts with the default storage.
CREATE TRIGGER initialize_sandbox_storage AFTER INSERT ON topics BEGIN
  INSERT INTO topic_sandbox_storage (topic_id, enabled, root_bytes, working_bytes, volume_bytes)
  SELECT NEW.id, enabled, root_bytes, working_bytes, volume_bytes FROM sandbox_storage_defaults WHERE id = 1;
END;

-- What the operator decided about a topic: archived, or stopped.
CREATE TABLE topic_views (
  node_id  TEXT NOT NULL,
  topic_id TEXT NOT NULL,
  archived INTEGER NOT NULL DEFAULT 0,
  stopped  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (node_id, topic_id)
);

-- A topic whose deletion its node has not confirmed yet.
CREATE TABLE forgotten_topics (
  topic_id          TEXT PRIMARY KEY,
  node_id           TEXT NOT NULL,
  operation_id      TEXT NOT NULL DEFAULT '',
  generation        INTEGER NOT NULL DEFAULT 0,
  attempts          INTEGER NOT NULL DEFAULT 0,
  last_tried_at     TEXT NOT NULL DEFAULT '',
  gave_up           INTEGER NOT NULL DEFAULT 0,
  last_error        TEXT NOT NULL DEFAULT '',
  manifest          TEXT NOT NULL,
  results           TEXT NOT NULL DEFAULT '',
  golden_context    TEXT NOT NULL DEFAULT '',
  golden_check_sent INTEGER NOT NULL DEFAULT 0,
  created_at        TEXT NOT NULL
);
CREATE INDEX forgotten_topics_pending ON forgotten_topics(gave_up, last_tried_at);

CREATE TABLE topic_lifecycles (
  topic_id                TEXT PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
  state                   TEXT NOT NULL,
  generation              INTEGER NOT NULL,
  resource_generation     INTEGER NOT NULL DEFAULT 0,
  revision                INTEGER NOT NULL,
  image                   TEXT NOT NULL DEFAULT '',
  dockerfile              TEXT NOT NULL DEFAULT '',
  harnesses               TEXT NOT NULL DEFAULT '',
  digest                  TEXT NOT NULL DEFAULT '',
  base_version            TEXT NOT NULL DEFAULT '',
  failure                 TEXT NOT NULL DEFAULT '',
  reconcile_daemon        TEXT NOT NULL DEFAULT '',
  reconcile_seq           INTEGER NOT NULL DEFAULT 0,
  reconcile_payload       TEXT NOT NULL DEFAULT '',
  idle_daemon             TEXT NOT NULL DEFAULT '',
  idle_seq                INTEGER NOT NULL DEFAULT 0,
  idle_payload            TEXT NOT NULL DEFAULT '',
  relay_declarations_json TEXT NOT NULL DEFAULT '[]',
  relay_armed_json        TEXT NOT NULL DEFAULT '{}',
  relay_proxy_json        TEXT NOT NULL DEFAULT 'null',
  applied_sandbox_config  TEXT
);

-- The one lifecycle operation a topic has in flight or last finished.
CREATE TABLE topic_operations (
  topic_id             TEXT PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
  id                   TEXT NOT NULL,
  kind                 TEXT NOT NULL,
  origin               TEXT NOT NULL DEFAULT '',
  status               TEXT NOT NULL,
  generation           INTEGER NOT NULL,
  phase                TEXT NOT NULL DEFAULT '',
  report_seq           INTEGER NOT NULL DEFAULT 0,
  daemon               TEXT NOT NULL DEFAULT '',
  last_payload         TEXT NOT NULL DEFAULT '',
  failure              TEXT NOT NULL DEFAULT '',
  warnings             TEXT NOT NULL DEFAULT '',
  cleanup              TEXT NOT NULL DEFAULT '',
  node_accepted        INTEGER NOT NULL DEFAULT 0,
  command_revision     INTEGER NOT NULL DEFAULT 0,
  image_tag            TEXT NOT NULL DEFAULT '',
  sandbox_storage_json TEXT NOT NULL DEFAULT '',
  relay_command_json   TEXT NOT NULL DEFAULT '',
  golden_check_sent    INTEGER NOT NULL DEFAULT 0,
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);
CREATE INDEX topic_operations_pending ON topic_operations(node_accepted, status);

CREATE TABLE topic_sandbox_storage (
  topic_id               TEXT PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
  enabled                INTEGER NOT NULL CHECK (enabled IN (0, 1)),
  root_bytes             INTEGER NOT NULL CHECK (root_bytes > 0),
  working_bytes          INTEGER NOT NULL CHECK (working_bytes > 0),
  volume_bytes           INTEGER NOT NULL CHECK (volume_bytes > 0),
  volume_incarnation     INTEGER NOT NULL DEFAULT 1 CHECK (volume_incarnation > 0),
  volume_provisioned     INTEGER NOT NULL DEFAULT 0 CHECK (volume_provisioned IN (0, 1)),
  purged_at              TEXT NOT NULL DEFAULT '',
  unclean_shutdown_at    TEXT NOT NULL DEFAULT '',
  deferred_cleanup_json  TEXT NOT NULL DEFAULT '{}',
  applied_json           TEXT NOT NULL DEFAULT '',
  observation_json       TEXT NOT NULL DEFAULT '',
  observation_daemon     TEXT NOT NULL DEFAULT '',
  observation_seq        INTEGER NOT NULL DEFAULT 0,
  observation_operation  TEXT NOT NULL DEFAULT '',
  observation_generation INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE checkout_reads (
  operation_id TEXT PRIMARY KEY NOT NULL,
  topic_id     TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  node_id      TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE
);

CREATE TABLE notices (
  id           TEXT PRIMARY KEY,
  node_id      TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  topic_id     TEXT NOT NULL DEFAULT '',
  source       TEXT NOT NULL,
  key          TEXT NOT NULL,
  title        TEXT NOT NULL,
  detail       TEXT NOT NULL DEFAULT '',
  count        INTEGER NOT NULL DEFAULT 1,
  first_at     TEXT NOT NULL,
  last_at      TEXT NOT NULL,
  dismissed_at TEXT,
  UNIQUE (node_id, topic_id, key)
);
CREATE INDEX notices_by_topic ON notices(topic_id);

CREATE TABLE browser_requests (
  id          TEXT PRIMARY KEY,
  topic_id    TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  node_id     TEXT NOT NULL,
  instance_id TEXT NOT NULL,
  url         TEXT,
  url_digest  TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  handled     INTEGER NOT NULL DEFAULT 0 CHECK (handled IN (0, 1))
);
CREATE INDEX browser_requests_pending ON browser_requests(handled, created_at, id);

-- Archiving a topic settles its browser requests and forgets their URLs.
CREATE TRIGGER archive_browser_requests_insert AFTER INSERT ON topic_views
WHEN NEW.archived = 1 BEGIN
  UPDATE browser_requests SET handled = 1, url = NULL WHERE topic_id = NEW.topic_id;
END;
CREATE TRIGGER archive_browser_requests_update AFTER UPDATE OF archived ON topic_views
WHEN NEW.archived = 1 BEGIN
  UPDATE browser_requests SET handled = 1, url = NULL WHERE topic_id = NEW.topic_id;
END;

CREATE TABLE mcp_topic_overrides (
  topic_id TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  tool     TEXT NOT NULL CHECK (tool <> ''),
  level    TEXT NOT NULL CHECK (level IN ('allow', 'approval', 'blocked')),
  PRIMARY KEY (topic_id, tool)
);

CREATE TABLE topic_ssh (
  topic_id     TEXT PRIMARY KEY NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  access_epoch INTEGER NOT NULL CHECK (typeof(access_epoch) = 'integer' AND access_epoch > 0),
  pending_json TEXT,
  applied_json TEXT
);

-- A topic's denied network destinations, as its node reported them.
CREATE TABLE topic_denials (
  topic_id   TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  direction  TEXT NOT NULL,
  protocol   TEXT NOT NULL,
  peer_kind  TEXT NOT NULL,
  peer       TEXT NOT NULL,
  port       TEXT NOT NULL,
  hostname   TEXT NOT NULL,
  count      INTEGER NOT NULL,
  reported   INTEGER NOT NULL,
  first_seen TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  PRIMARY KEY (topic_id, direction, protocol, peer_kind, peer, port, hostname)
);

CREATE TABLE topic_denial_saturation (
  topic_id  TEXT PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
  count     INTEGER NOT NULL,
  reported  INTEGER NOT NULL,
  last_seen TEXT NOT NULL
);

CREATE TABLE topic_network_applied (
  topic_id               TEXT PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
  generation             INTEGER NOT NULL,
  environment_generation INTEGER NOT NULL DEFAULT 0,
  applied_at             TEXT NOT NULL,
  allow_json             TEXT NOT NULL,
  fleet_allow_json       TEXT NOT NULL DEFAULT 'null',
  fleet_applied_at       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE topic_vault (
  topic_id     TEXT PRIMARY KEY NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  revision     INTEGER NOT NULL CHECK (revision >= 0),
  enabled      INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
  access_epoch INTEGER NOT NULL DEFAULT 0
    CHECK (typeof(access_epoch) = 'integer' AND access_epoch BETWEEN 0 AND 9223372036854775807)
);

CREATE TABLE topic_vault_grants (
  id            TEXT PRIMARY KEY NOT NULL,
  topic_id      TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  kind          TEXT NOT NULL CHECK (kind IN ('agent', 'build', 'secret')),
  name          TEXT NOT NULL DEFAULT '',
  host          TEXT NOT NULL DEFAULT '',
  identity_json TEXT NOT NULL,
  network_json  TEXT NOT NULL,
  guest         INTEGER NOT NULL DEFAULT 0 CHECK (guest IN (0, 1)),
  retired       INTEGER NOT NULL DEFAULT 0 CHECK (retired IN (0, 1)),
  issued_until  TEXT NOT NULL DEFAULT '',
  CHECK ((kind = 'agent' AND name <> '' AND host = '')
      OR (kind = 'build' AND name = '' AND host <> '')
      OR (kind = 'secret' AND name <> '' AND host = '')),
  -- Only a registry mapping can be handed to the guest; an agent identity and a
  -- minted value never leave the node.
  CHECK (guest = 0 OR kind = 'build')
);
CREATE INDEX topic_vault_grants_topic ON topic_vault_grants(topic_id);
CREATE UNIQUE INDEX topic_vault_grants_current_agent ON topic_vault_grants(topic_id, name) WHERE kind = 'agent' AND retired = 0;
CREATE UNIQUE INDEX topic_vault_grants_current_build ON topic_vault_grants(topic_id, host) WHERE kind = 'build' AND retired = 0;
CREATE UNIQUE INDEX topic_vault_grants_current_secret ON topic_vault_grants(topic_id, name) WHERE kind = 'secret' AND retired = 0;

CREATE TABLE topic_vault_network_applied (
  topic_id     TEXT PRIMARY KEY NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  generation   INTEGER NOT NULL CHECK (typeof(generation) = 'integer' AND generation BETWEEN 0 AND 9223372036854775807),
  operation_id TEXT NOT NULL CHECK (length(trim(operation_id)) > 0),
  incarnation  TEXT NOT NULL CHECK (length(trim(incarnation)) > 0),
  hosts_json   TEXT NOT NULL,
  applied_at   TEXT NOT NULL
);

CREATE TABLE fleet_settings (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  revision INTEGER NOT NULL CHECK (revision >= 0)
);
INSERT INTO fleet_settings (id, revision) VALUES (1, 0);

CREATE TABLE fleet_credentials (
  id          TEXT PRIMARY KEY,
  label       TEXT NOT NULL UNIQUE,
  algorithm   TEXT NOT NULL,
  fingerprint TEXT NOT NULL UNIQUE,
  public_key  TEXT NOT NULL UNIQUE,
  private_key TEXT NOT NULL,
  created_at  TEXT NOT NULL
);

CREATE TABLE fleet_machines (
  id            TEXT PRIMARY KEY,
  name          TEXT NOT NULL UNIQUE,
  aliases       TEXT NOT NULL DEFAULT '[]',
  description   TEXT NOT NULL DEFAULT '',
  endpoint      TEXT NOT NULL,
  port          INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
  account       TEXT NOT NULL,
  credential_id TEXT NOT NULL REFERENCES fleet_credentials(id),
  host_key      TEXT NOT NULL,
  created_at    TEXT NOT NULL
);

CREATE TABLE fleet_machine_nodes (
  machine_id TEXT NOT NULL REFERENCES fleet_machines(id) ON DELETE CASCADE,
  node_id    TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  PRIMARY KEY (machine_id, node_id)
);

CREATE TABLE topic_fleet_shares (
  topic_id   TEXT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  machine_id TEXT NOT NULL REFERENCES fleet_machines(id) ON DELETE CASCADE,
  policy     TEXT NOT NULL CHECK (policy IN ('deny', 'approval', 'allow')),
  PRIMARY KEY (topic_id, machine_id)
);

CREATE TABLE fleet_pending_requests (
  id            TEXT PRIMARY KEY,
  topic_id      TEXT NOT NULL,
  machine_id    TEXT NOT NULL,
  node_id       TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  connection_id TEXT NOT NULL,
  expires_at    TEXT NOT NULL,
  decision      TEXT NOT NULL DEFAULT '' CHECK (decision IN ('', 'once', 'timed', 'topic', 'deny')),
  FOREIGN KEY (topic_id, machine_id) REFERENCES topic_fleet_shares(topic_id, machine_id) ON DELETE CASCADE
);
CREATE INDEX fleet_pending_by_machine ON fleet_pending_requests(machine_id);
CREATE INDEX fleet_pending_by_topic ON fleet_pending_requests(topic_id);

CREATE TABLE fleet_permits (
  topic_id   TEXT NOT NULL,
  machine_id TEXT NOT NULL,
  kind       TEXT NOT NULL CHECK (kind IN ('timed', 'topic')),
  expires_at TEXT,
  PRIMARY KEY (topic_id, machine_id),
  FOREIGN KEY (topic_id, machine_id) REFERENCES topic_fleet_shares(topic_id, machine_id) ON DELETE CASCADE,
  CHECK ((kind = 'timed' AND expires_at IS NOT NULL) OR (kind != 'timed' AND expires_at IS NULL))
);
CREATE INDEX fleet_permits_by_machine ON fleet_permits(machine_id);`,
	},
	{
		// IDL 0114. The switch opens no destination a topic did not already
		// have: an existing topic gets it on, and its last boot counts as
		// one with it on, only when that boot's stamp composed the
		// `anthropic` login among its services (a default-image topic that
		// did not narrow away claude-code, or a custom image that declared
		// claude-code). Every other booted topic gets it off with its last
		// boot off, so no restart is shown as owed. A topic that never
		// booted keeps its creation answer, on.
		name: "add the per-topic Claude Desktop switch",
		up: `
ALTER TABLE topics ADD COLUMN claude_desktop INTEGER NOT NULL DEFAULT 1 CHECK (claude_desktop IN (0, 1));
ALTER TABLE topics ADD COLUMN create_claude_desktop INTEGER NOT NULL DEFAULT 1 CHECK (create_claude_desktop IN (0, 1));`,
		goUp: claudeDesktopFromAppliedLogins,
	},
}

// SchemaVersion is how far the schema goes, which is what a fresh database is
// brought up to.
func SchemaVersion() int {
	return len(migrations)
}

type migrationDB interface {
	rowQuerier
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

// migrate brings a database up to date, and refuses one it cannot.
//
// Each migration is its own transaction with its own version bump, so an
// interrupted upgrade leaves a database that is some whole number of steps
// along rather than half of one.
func migrate(ctx context.Context, db migrationDB) error {
	applied, err := userVersion(ctx, db)
	if err != nil {
		return err
	}
	if err := checkSchemaOwner(ctx, db, applied); err != nil {
		return err
	}

	if applied > len(migrations) {
		return fmt.Errorf(
			"%w: this database is at version %d, and this hub only knows %d; "+
				"it was written by a newer hub, so upgrade this one rather than downgrading the file",
			ErrSchema, applied, len(migrations),
		)
	}

	for step := applied; step < len(migrations); step++ {
		if err := apply(ctx, db, step, migrations[step]); err != nil {
			return err
		}
	}

	return nil
}

// ForeignSchema reports whether hubd refuses a database because these
// migrations did not create it. Version handling: a file is accepted only when
// it is new (version 0, no application id, no schema objects) or carries
// ApplicationID with at least the baseline applied; anything else holds tables
// of another shape that no migration here can upgrade. The doctor applies the
// same rule to report the refusal before hubd starts.
func ForeignSchema(applied int, applicationID int64, objects int) bool {
	if applied > 0 {
		return applicationID != ApplicationID
	}
	return applicationID != 0 || objects != 0
}

// checkSchemaOwner refuses a database these migrations did not create.
func checkSchemaOwner(ctx context.Context, db rowQuerier, applied int) error {
	var id int64
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil {
		return fmt.Errorf("read schema marker: %w", err)
	}
	var objects int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	if !ForeignSchema(applied, id, objects) {
		return nil
	}

	return fmt.Errorf(
		"%w: this database was not created by distributed-sbx hubd (schema version %d, application id %d), "+
			"and hubd cannot migrate it; it needs a fresh database: move the file aside and start the hub again",
		ErrSchema, applied, id,
	)
}

func apply(ctx context.Context, db migrationDB, step int, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: migration %d (%s): begin: %w", ErrSchema, step+1, m.name, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, m.up); err != nil {
		return fmt.Errorf("%w: migration %d (%s) failed: %w", ErrSchema, step+1, m.name, err)
	}
	if m.goUp != nil {
		if err := m.goUp(ctx, tx); err != nil {
			return fmt.Errorf("%w: migration %d (%s) failed: %w", ErrSchema, step+1, m.name, err)
		}
	}

	// Not a parameter, because a pragma takes none. The value is this loop's
	// own index into a literal list, so there is nothing here to inject.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", step+1)); err != nil {
		return fmt.Errorf("%w: migration %d (%s): version bump: %w", ErrSchema, step+1, m.name, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: migration %d (%s): commit: %w", ErrSchema, step+1, m.name, err)
	}

	return nil
}

// userVersion is how many migrations a file has had. Zero for a database nobody
// has touched.
func userVersion(ctx context.Context, db rowQuerier) (int, error) {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}

	return version, nil
}

// claudeDesktopFromAppliedLogins sets the Claude Desktop switch of every booted
// topic from its applied stamp. Go, not SQL: the stamp's YAML is stored as
// base64 inside the JSON column, which SQLite cannot decode.
func claudeDesktopFromAppliedLogins(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT topic_id, applied_sandbox_config FROM topic_lifecycles WHERE applied_sandbox_config IS NOT NULL")
	if err != nil {
		return fmt.Errorf("read applied sandbox configurations: %w", err)
	}
	opened := map[string]bool{}
	for rows.Next() {
		var topicID, raw string
		if err := rows.Scan(&topicID, &raw); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read applied sandbox configuration: %w", err)
		}
		on, err := appliedAnthropicLogin(raw)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("topic %s: %w; restore the database backup distributed-doctor took before this update, "+
				"or delete the topic with the previous hub version, then update again", topicID, err)
		}
		opened[topicID] = on
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read applied sandbox configurations: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read applied sandbox configurations: %w", err)
	}
	for topicID, on := range opened {
		if _, err := tx.ExecContext(ctx, "UPDATE topics SET claude_desktop = ? WHERE id = ?", on, topicID); err != nil {
			return fmt.Errorf("set Claude Desktop switch of topic %s: %w", topicID, err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE topic_lifecycles SET applied_sandbox_config = json_set(applied_sandbox_config, '$.claudeDesktop', json(?)) WHERE topic_id = ?",
			map[bool]string{true: "true", false: "false"}[on], topicID); err != nil {
			return fmt.Errorf("stamp Claude Desktop switch of topic %s: %w", topicID, err)
		}
	}
	return nil
}

// appliedAnthropicLogin reads whether a stored applied configuration's stamp
// composed the anthropic login. The structs freeze the stored format of this
// migration's time, so later changes to AppliedSandboxConfig or the stamp
// types do not change what the migration reads.
func appliedAnthropicLogin(raw string) (bool, error) {
	var applied struct {
		Stamp *struct {
			YAML []byte `json:"yaml"`
		} `json:"stamp"`
	}
	if err := json.Unmarshal([]byte(raw), &applied); err != nil {
		return false, fmt.Errorf("decode applied sandbox configuration: %w", err)
	}
	// Disk integrity: a booted topic's applied configuration always carries
	// its stamp; one without is not guessed at.
	if applied.Stamp == nil {
		return false, errors.New("applied sandbox configuration has no stamp")
	}
	var stamp struct {
		Secrets struct {
			Services []string `yaml:"services"`
		} `yaml:"secrets"`
	}
	if err := yaml.Unmarshal(applied.Stamp.YAML, &stamp); err != nil {
		return false, fmt.Errorf("decode applied sandbox configuration stamp: %w", err)
	}
	return slices.Contains(stamp.Secrets.Services, "anthropic"), nil
}
