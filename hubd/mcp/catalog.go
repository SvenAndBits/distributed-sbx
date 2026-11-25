package mcp

// Tool describes one operator-route binding. Binding is hubd-only metadata.
type Tool struct {
	Name         string         `json:"name"`
	Group        string         `json:"group"`
	Title        string         `json:"title"`
	Description  string         `json:"description"`
	Info         string         `json:"info,omitempty"`
	DefaultLevel string         `json:"defaultLevel"`
	InputSchema  map[string]any `json:"inputSchema"`
	Binding      Binding        `json:"-"`
}
