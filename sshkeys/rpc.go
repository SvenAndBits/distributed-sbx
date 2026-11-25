package sshkeys

import "golang.org/x/crypto/ssh/agent"

// ContextRequest asks for hub-owned pending/applied state, never a fresh capture.
type ContextRequest struct {
	TopicID    string `json:"topicId"`
	Generation uint64 `json:"generation"`
}

// BindingRequest acknowledges or exercises an exact guest boot binding.
type BindingRequest struct {
	TopicID string  `json:"topicId"`
	Binding Binding `json:"binding"`
}

type IdentitiesResponse struct {
	Keys []Key `json:"keys"`
}

type SignRequest struct {
	TopicID string               `json:"topicId"`
	Binding Binding              `json:"binding"`
	KeyID   string               `json:"keyId"`
	Data    []byte               `json:"data"`
	Flags   agent.SignatureFlags `json:"flags"`
}

type SignResponse struct {
	Format string `json:"format"`
	Blob   []byte `json:"blob"`
}

// MaxSignDataBytes bounds one agent signing payload before any private-key work.
const MaxSignDataBytes = 256 << 10
