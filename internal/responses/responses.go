package responses

import "github.com/alexei-led/codex-router/internal/config"

// Request headers the proxy reads.
const (
	HeaderTurnMetadata = "X-Codex-Turn-Metadata"
	HeaderSubagent     = "X-Openai-Subagent"
	// HeaderAccount is the ChatGPT account the request bills to. Only its
	// hash (Meta.Account) leaves the proxy; the raw value goes upstream only.
	HeaderAccount = "ChatGPT-Account-ID"
)

// Response headers the proxy strips: Codex reads them as the served model and
// warns on a mismatch (research §3.1).
const (
	HeaderModel  = "Openai-Model"
	HeaderXModel = "X-Openai-Model"
)

// Kind says whether a request is a routable user step or must pass through
// unchanged (compaction, subagent, any other or unknown request kind).
type Kind string

const (
	KindUserStep    Kind = "user-step"
	KindPassthrough Kind = "passthrough"
)

// Meta is the parsed x-codex-turn-metadata header plus the subagent
// header. RequestKind is "turn" for a user step, "compaction" for a
// compaction request. ThreadSource says who started the thread. Account is
// AccountHash of the ChatGPT-Account-ID header, empty when it is missing.
type Meta struct {
	SessionID    string
	ThreadID     string
	TurnID       string
	RequestKind  string
	ThreadSource string
	Subagent     string
	Account      string
	// RequestID correlates a proxy request with its usage observation. Empty
	// on older edge links; those observations cannot seed context anchors.
	RequestID string   `json:"request_id,omitempty"`
	Receipt   *Receipt `json:"receipt,omitempty"`
}

// Outcome describes how a single upstream attempt ended.
type Outcome string

const (
	OutcomeCompleted         Outcome = "completed"
	OutcomeProviderError     Outcome = "provider-error"
	OutcomeClientCanceled    Outcome = "client-canceled"
	OutcomeUpstreamError     Outcome = "upstream-error"
	OutcomeMissingCompletion Outcome = "missing-completion"
)

// Receipt is set by the edge on observation only. Sent reflects the bytes
// forwarded upstream, so it can differ from the engine's selected route.
type Receipt struct {
	Sent             config.Route `json:"sent"`
	ServiceTier      string       `json:"service_tier,omitempty"`
	Outcome          Outcome      `json:"outcome"`
	RetryAfterMillis int64        `json:"retry_after_ms,omitempty"`
}

// Item is one input item, flattened. Fields not used by a type stay empty;
// unknown types keep only Type.
type Item struct {
	Type      string
	Role      string
	ID        string
	Name      string
	CallID    string
	Text      string
	Output    string
	Arguments string
}

// Request is the parsed body. Bytes is the raw body length; the raw body is
// kept inside for Apply.
type Request struct {
	Model               string
	Effort              config.Effort
	ServiceTier         string
	PersistentReasoning bool
	Input               []Item
	Bytes               int

	raw      []byte
	contexts []Context
}

// Rewrite is what the router changes: model and reasoning.effort. An empty
// Effort keeps the effort Codex sent.
type Rewrite struct {
	Model  string
	Effort config.Effort
}

// Usage is the usage block of response.completed.
type Usage struct {
	InputTokens       int
	CachedInputTokens int
	OutputTokens      int
	TotalTokens       int
	ServiceTier       string `json:"service_tier,omitempty"`
}
