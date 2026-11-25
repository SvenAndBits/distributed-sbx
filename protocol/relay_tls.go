package protocol

const RelayCABundlePath = "/run/distributed/ca-bundle.pem"

// RelayGuestTLS is delivery-only TLS material. Only ExpiresAt may be retained
// as armed boot evidence; neither hub command pins nor node custody store it.
type RelayGuestTLS struct {
	CA          string `json:"ca"`
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"privateKey"`
	ExpiresAt   string `json:"expiresAt"`
}

// Formatting a command must never print the leaf's private key.
func (RelayGuestTLS) String() string     { return "RelayGuestTLS{REDACTED}" }
func (t RelayGuestTLS) GoString() string { return t.String() }

// RelayProxyStatus is a node observation, not desired listener configuration.
type RelayProxyStatus struct {
	ObservedAt string `json:"observedAt,omitempty"`
	Up         bool   `json:"up"`
	Port       int    `json:"port,omitempty"`
	Error      string `json:"error,omitempty"`
}
