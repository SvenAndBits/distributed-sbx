package vm

// RegistryAuth is the credential a topic's VM image is pulled with: the hub's
// global Docker username and PAT, handed down by the node only when this
// release selected the default image because the project config named none.
// nil means the pull is unauthenticated — an explicit project image never
// carries the credential. The pair lives in memory for the one create call and
// is never persisted, logged, or placed in command arguments.
type RegistryAuth struct {
	Username string
	Password string
}
