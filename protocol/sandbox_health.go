package protocol

// SandboxHealth is one shared answer for the topic badge and status card.
// Unknown observations cannot establish healthy; issues clear with their facts.
type SandboxHealth struct {
	Status         string               `json:"status"`
	Issues         []SandboxHealthIssue `json:"issues"`
	Revision       uint64               `json:"revision"`
	RelayRetryable bool                 `json:"relayRetryable"`
	RelayWorking   bool                 `json:"relayWorking"`
}

type SandboxHealthIssue struct {
	Key      string `json:"key"`
	Source   string `json:"source"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}
