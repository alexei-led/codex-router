package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
)

// ReasoningLevel is one entry of supported_reasoning_levels.
type ReasoningLevel struct {
	Effort config.Effort `json:"effort"`
}

// Model is one catalog entry. Only the fields the router reads are decoded.
type Model struct {
	Slug             string           `json:"slug"`
	Visibility       string           `json:"visibility"`
	ContextWindow    int              `json:"context_window"`
	MaxContextWindow int              `json:"max_context_window"`
	EffectivePercent int              `json:"effective_context_window_percent"`
	CompHash         string           `json:"comp_hash"`
	ResponsesLite    bool             `json:"use_responses_lite"`
	ToolMode         string           `json:"tool_mode"`
	ReasoningLevels  []ReasoningLevel `json:"supported_reasoning_levels"`
	// DefaultEffort is the effort Codex runs the model at when its settings
	// name none.
	DefaultEffort config.Effort `json:"default_reasoning_level"`
}

// defaultEffectivePercent is Codex's value when /models omits
// effective_context_window_percent, as the live body does
// (codex-rs/protocol/src/openai_models.rs).
const defaultEffectivePercent = 95

// UnmarshalJSON applies Codex's default for an absent
// effective_context_window_percent; an explicit 0 stays 0.
func (m *Model) UnmarshalJSON(b []byte) error {
	type plain Model
	p := plain{EffectivePercent: defaultEffectivePercent}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*m = Model(p)
	return nil
}

// Group is the compatibility key: a per-step rewrite is safe only between
// models with an equal Group (research §1.2, spikes 3-5). A Snapshot carries
// it on the control wire, so its JSON names are spelled out and pinned by
// internal/control's protocol-v2 fixtures.
type Group struct {
	CompHash string `json:"CompHash"`
	Lite     bool   `json:"Lite"`
	ToolMode string `json:"ToolMode"`
}

// Catalog is a parsed /models body.
type Catalog struct {
	Models        map[string]Model
	contextWindow int
}

// Source is what consumers read the current catalog through.
type Source interface {
	Current() Catalog
}

// ToolModeNone is the tool_mode of an entry that has no tool_mode field.
const ToolModeNone = "none"

type modelsBody struct {
	Models []Model `json:"models"`
}

func newCatalog(models []Model) Catalog {
	c := Catalog{Models: make(map[string]Model, len(models))}
	for _, m := range models {
		if m.ToolMode == "" {
			m.ToolMode = ToolModeNone
		}
		c.Models[m.Slug] = m
	}
	return c
}

// Parse decodes a /models response body.
func Parse(body []byte) (Catalog, error) {
	var b modelsBody
	if err := json.Unmarshal(body, &b); err != nil {
		return Catalog{}, fmt.Errorf("parse models: %w", err)
	}
	return newCatalog(b.Models), nil
}

// CacheFile is Codex's models cache in a Codex home.
const CacheFile = "models_cache.json"

// LoadCache reads a models_cache.json. A missing file yields an empty
// catalog, not an error. The file is never written.
func LoadCache(path string) (Catalog, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newCatalog(nil), nil
	}
	if err != nil {
		return Catalog{}, fmt.Errorf("read models cache: %w", err)
	}
	var f modelsBody
	if err := json.Unmarshal(data, &f); err != nil {
		return Catalog{}, fmt.Errorf("parse models cache: %w", err)
	}
	return newCatalog(f.Models), nil
}

// GroupOf returns the compatibility group of slug.
func (c Catalog) GroupOf(slug string) (Group, bool) {
	m, ok := c.Models[slug]
	if !ok || m.CompHash == "" {
		return Group{}, false
	}
	return Group{CompHash: m.CompHash, Lite: m.ResponsesLite, ToolMode: m.ToolMode}, true
}

// Compatible reports whether both models are known and share a Group.
func (c Catalog) Compatible(a, b string) bool {
	ga, okA := c.GroupOf(a)
	gb, okB := c.GroupOf(b)
	return okA && okB && ga == gb
}

// Window is the usable context in tokens, after applying the Codex override
// and reserving the model's advertised headroom.
// A missing model, or a non-positive window or percent, is unknown.
func (c Catalog) Window(slug string) (int, bool) {
	m, ok := c.Models[slug]
	if !ok || m.EffectivePercent <= 0 {
		return 0, false
	}
	window := m.ContextWindow
	if c.contextWindow > 0 {
		window = c.contextWindow
		if m.MaxContextWindow > 0 {
			window = min(window, m.MaxContextWindow)
		}
	}
	if window <= 0 {
		return 0, false
	}
	return window/100*m.EffectivePercent + window%100*m.EffectivePercent/100, true
}

// Store holds the current catalog for concurrent readers and writers.
type Store struct {
	mu sync.RWMutex
	c  Catalog
}

// Current returns the latest catalog; the zero Catalog before the first Set.
func (s *Store) Current() Catalog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.c
}

// SetContextWindow sets the native Codex override independently of catalog refreshes.
func (s *Store) SetContextWindow(tokens int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.c.contextWindow = tokens
}

// Set replaces the catalog.
func (s *Store) Set(c Catalog) {
	s.mu.Lock()
	c.contextWindow = s.c.contextWindow
	s.c = c
	s.mu.Unlock()
}

// CacheCheckEvery is how often a CacheWatch looks at its file at most.
const CacheCheckEvery = 5 * time.Second

// CacheWatch reloads a models_cache.json into a Store when Codex rewrites
// it, for a router that sees no /models replies and outlives Codex's model
// refreshes (the brain).
type CacheWatch struct {
	path  string
	store *Store
	now   func() time.Time

	mu   sync.Mutex
	next time.Time // no look before this
	mod  time.Time // the file as last looked at
	size int64
}

// NewCacheWatch watches the cache at path for store; a nil now is time.Now.
func NewCacheWatch(path string, store *Store, now func() time.Time) *CacheWatch {
	if now == nil {
		now = time.Now
	}
	return &CacheWatch{path: path, store: store, now: now}
}

// Check looks at the file, at most once per CacheCheckEvery, and when its
// modification time or size changed loads it into the store. A missing file
// changes nothing. A file that does not read or parse keeps the last catalog
// and is tried again once it changes. reloaded reports a new catalog.
func (w *CacheWatch) Check() (reloaded bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if now.Before(w.next) {
		return false, nil
	}
	w.next = now.Add(CacheCheckEvery)
	fi, err := os.Stat(w.path)
	if err != nil || fi.ModTime().Equal(w.mod) && fi.Size() == w.size {
		return false, nil
	}
	w.mod, w.size = fi.ModTime(), fi.Size()
	c, err := LoadCache(w.path)
	if err != nil {
		return false, err
	}
	w.store.Set(c)
	return true, nil
}
