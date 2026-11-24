package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/queue"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/statemachine"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	// KnobConcurrency is the allowlisted runtime knob controlling max parallel runs (light agent slots).
	KnobConcurrency = "concurrency"
	// KnobVerifyConcurrency is the allowlisted runtime knob controlling max parallel heavy verify steps.
	KnobVerifyConcurrency = "verify_concurrency"
	// KnobRetroMaxPRsPerWeek is the allowlisted runtime knob controlling the weekly retro PR cap.
	KnobRetroMaxPRsPerWeek = "retro_max_prs_per_week"

	defaultConcurrencyValue       = 1
	minConcurrencyValue           = 1
	maxConcurrencyValue           = 32
	defaultVerifyConcurrencyValue = statemachine.DefaultVerifyConcurrency
	minVerifyConcurrencyValue     = 1
	defaultRetroMaxPRsValue       = 2
	minRetroMaxPRsValue           = 0
	maxRetroMaxPRsValue           = retro.MaxKnobWeeklyPRCap
	maxKnobUpdateBodyBytes        = 16 * 1024
)

// ConcurrencySetter is optionally implemented by schedulers supporting live concurrency updates.
type ConcurrencySetter interface {
	SetConcurrency(n int)
}

// VerifyConcurrencySetter is optionally implemented by verify gates supporting live limit updates.
type VerifyConcurrencySetter interface {
	SetLimit(n int)
}

var (
	_ ConcurrencySetter       = (*queue.Scheduler)(nil)
	_ VerifyConcurrencySetter = (*statemachine.VerifyGate)(nil)
)

// KnobSpec defines an allowlisted, bounded runtime-mutable integer knob.
type KnobSpec struct {
	Key         string `json:"key"`
	Default     int    `json:"default"`
	Min         int    `json:"min"`
	Max         int    `json:"max"`
	Description string `json:"description"`
}

// KnobState is the API representation of an allowlisted runtime knob and its current value.
type KnobState struct {
	Key         string     `json:"key"`
	Value       int        `json:"value"`
	Default     int        `json:"default"`
	Min         int        `json:"min"`
	Max         int        `json:"max"`
	Description string     `json:"description"`
	UpdatedBy   string     `json:"updated_by,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

// ListKnobsResponse is returned by GET /api/v1/knobs.
type ListKnobsResponse struct {
	Knobs []KnobState `json:"knobs"`
}

// KnobRegistry holds the allowlisted runtime knobs and enforces key & bounds validation.
type KnobRegistry struct {
	ordered []KnobSpec
	byKey   map[string]KnobSpec
}

// DefaultKnobSpecs returns the built-in runtime-safe knob specifications with fallback defaults.
func DefaultKnobSpecs() []KnobSpec {
	return defaultKnobSpecsWithDefaults(defaultConcurrencyValue, defaultVerifyConcurrencyValue, maxConcurrencyValue, defaultRetroMaxPRsValue)
}

func defaultKnobSpecsWithDefaults(concurrencyDefault, verifyConcurrencyDefault, maxConcurrency, retroCapDefault int) []KnobSpec {
	if maxConcurrency < minConcurrencyValue {
		maxConcurrency = maxConcurrencyValue
	}
	if concurrencyDefault < minConcurrencyValue {
		concurrencyDefault = minConcurrencyValue
	}
	if concurrencyDefault > maxConcurrency {
		concurrencyDefault = maxConcurrency
	}
	if verifyConcurrencyDefault < minVerifyConcurrencyValue {
		verifyConcurrencyDefault = minVerifyConcurrencyValue
	}
	if verifyConcurrencyDefault > maxConcurrency {
		verifyConcurrencyDefault = maxConcurrency
	}
	if retroCapDefault < minRetroMaxPRsValue {
		retroCapDefault = minRetroMaxPRsValue
	}
	if retroCapDefault > maxRetroMaxPRsValue {
		retroCapDefault = maxRetroMaxPRsValue
	}

	return []KnobSpec{
		{
			Key:         KnobConcurrency,
			Default:     concurrencyDefault,
			Min:         minConcurrencyValue,
			Max:         maxConcurrency,
			Description: "Maximum concurrent runs admitted on light agent slots",
		},
		{
			Key:         KnobVerifyConcurrency,
			Default:     verifyConcurrencyDefault,
			Min:         minVerifyConcurrencyValue,
			Max:         maxConcurrency,
			Description: "Maximum concurrent heavy verify (build/test/lint) executions",
		},
		{
			Key:         KnobRetroMaxPRsPerWeek,
			Default:     retroCapDefault,
			Min:         minRetroMaxPRsValue,
			Max:         maxRetroMaxPRsValue,
			Description: "Maximum automated retro pull requests opened per rolling 7-day window",
		},
	}
}

// NewKnobRegistry builds a KnobRegistry from the given specifications.
func NewKnobRegistry(specs []KnobSpec) *KnobRegistry {
	ordered := make([]KnobSpec, len(specs))
	copy(ordered, specs)
	byKey := make(map[string]KnobSpec, len(ordered))
	for _, spec := range ordered {
		byKey[spec.Key] = spec
	}
	return &KnobRegistry{
		ordered: ordered,
		byKey:   byKey,
	}
}

// NewDefaultKnobRegistry builds a KnobRegistry using defaults derived from cfg and initialConcurrency.
func NewDefaultKnobRegistry(cfg *config.Config, initialConcurrency int) *KnobRegistry {
	maxSlots := maxConcurrencyValue
	verifyDefault := defaultVerifyConcurrencyValue
	concDefault := initialConcurrency
	retroDefault := defaultRetroMaxPRsValue
	if cfg != nil {
		if cfg.Concurrency.MaxSlots > 0 {
			maxSlots = cfg.Concurrency.MaxSlots
		}
		if concDefault <= 0 && cfg.Concurrency.AgentSlots > 0 {
			concDefault = cfg.Concurrency.AgentSlots
		}
		if cfg.Concurrency.VerifySlots > 0 {
			verifyDefault = cfg.Concurrency.VerifySlots
		}
		if cfg.Retro.MaxPRsPerWeek > 0 {
			retroDefault = cfg.Retro.MaxPRsPerWeek
		} else if cfg.Retro.Enabled {
			retroDefault = 0
		}
	}
	if concDefault <= 0 {
		concDefault = defaultConcurrencyValue
	}
	return NewKnobRegistry(defaultKnobSpecsWithDefaults(concDefault, verifyDefault, maxSlots, retroDefault))
}

// Spec returns the KnobSpec for key if it is allowlisted.
func (r *KnobRegistry) Spec(key string) (KnobSpec, bool) {
	if r == nil {
		return KnobSpec{}, false
	}
	spec, ok := r.byKey[strings.TrimSpace(key)]
	return spec, ok
}

// Specs returns all allowlisted KnobSpecs in deterministic order.
func (r *KnobRegistry) Specs() []KnobSpec {
	if r == nil {
		return nil
	}
	out := make([]KnobSpec, len(r.ordered))
	copy(out, r.ordered)
	return out
}

// ValidateKnob validates that key is allowlisted and value is an integer within [Min, Max].
func (r *KnobRegistry) ValidateKnob(key string, value any) (int, error) {
	cleanKey := strings.TrimSpace(key)
	spec, ok := r.Spec(cleanKey)
	if !ok {
		return 0, fmt.Errorf("unknown runtime knob %q", cleanKey)
	}
	intVal, err := parseStrictIntValue(value)
	if err != nil {
		return 0, fmt.Errorf("knob %q: %w", cleanKey, err)
	}
	if intVal < spec.Min || intVal > spec.Max {
		return 0, fmt.Errorf("knob %q value %d out of bounds [%d, %d]", cleanKey, intVal, spec.Min, spec.Max)
	}
	return intVal, nil
}

// ValidateKnob validates key and value against DefaultKnobSpecs.
func ValidateKnob(key string, value any) (int, error) {
	return NewKnobRegistry(DefaultKnobSpecs()).ValidateKnob(key, value)
}

func parseStrictIntValue(value any) (int, error) {
	switch v := value.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case int32:
		return int(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("value must be an integer")
		}
		return int(v), nil
	case json.Number:
		s := strings.TrimSpace(v.String())
		if s == "" || strings.ContainsAny(s, ".eE") {
			return 0, fmt.Errorf("value must be an integer")
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("value must be an integer: %w", err)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("value must be an integer")
	}
}

func (s *Server) handleListKnobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := ActorFromContext(r.Context()); !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	storedKnobs, err := s.store.ListKnobs(r.Context())
	if err != nil {
		s.logger.Error("list runtime knobs failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list runtime knobs")
		return
	}
	byKey := make(map[string]store.Knob, len(storedKnobs))
	for _, k := range storedKnobs {
		byKey[k.Key] = k
	}

	specs := s.knobs.Specs()
	states := make([]KnobState, 0, len(specs))
	for _, spec := range specs {
		state := KnobState{
			Key:         spec.Key,
			Value:       spec.Default,
			Default:     spec.Default,
			Min:         spec.Min,
			Max:         spec.Max,
			Description: spec.Description,
		}
		if k, ok := byKey[spec.Key]; ok {
			if parsed, err := strconv.Atoi(strings.TrimSpace(k.Value)); err == nil && parsed >= spec.Min && parsed <= spec.Max {
				state.Value = parsed
				state.UpdatedBy = k.UpdatedBy
				ts := k.UpdatedAt
				state.UpdatedAt = &ts
			}
		}
		states = append(states, state)
	}

	writeJSON(w, http.StatusOK, ListKnobsResponse{Knobs: states})
}

func (s *Server) handlePatchKnob(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "store not initialized")
		return
	}

	key := strings.TrimSpace(r.PathValue("key"))
	spec, allowed := s.knobs.Spec(key)
	if !allowed {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown runtime knob %q", key))
		return
	}

	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxKnobUpdateBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeError(w, http.StatusBadRequest, "request body is required")
		return
	}

	var body struct {
		Value json.RawMessage `json:"value"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return
	}
	if len(bytes.TrimSpace(body.Value)) == 0 {
		writeError(w, http.StatusBadRequest, "value is required")
		return
	}

	var decodedVal any
	valDec := json.NewDecoder(bytes.NewReader(body.Value))
	valDec.UseNumber()
	if err := valDec.Decode(&decodedVal); err != nil {
		writeError(w, http.StatusBadRequest, "value must be an integer")
		return
	}

	newVal, err := s.knobs.ValidateKnob(key, decodedVal)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	prevVal := spec.Default
	if existing, err := s.store.GetKnob(r.Context(), key); err == nil {
		if parsed, pErr := strconv.Atoi(strings.TrimSpace(existing.Value)); pErr == nil {
			prevVal = parsed
		}
	}

	if err := s.store.SetKnob(r.Context(), store.Knob{
		Key:       key,
		Value:     strconv.Itoa(newVal),
		UpdatedBy: p.ActorID,
	}); err != nil {
		s.logger.Error("persist runtime knob failed", "key", key, "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to persist runtime knob")
		return
	}

	updatedAt := time.Now().UTC()
	if persisted, err := s.store.GetKnob(r.Context(), key); err == nil {
		updatedAt = persisted.UpdatedAt
	}

	if _, err := s.store.AppendEvent(r.Context(), store.Event{
		EventType: "knob_updated",
		ActorType: p.ActorType,
		ActorID:   p.ActorID,
		PayloadJSON: mustJSON(map[string]any{
			"key":            key,
			"value":          newVal,
			"previous_value": prevVal,
			"default":        spec.Default,
			"min":            spec.Min,
			"max":            spec.Max,
		}),
		CreatedAt: updatedAt,
	}); err != nil {
		s.logger.Warn("failed to append knob_updated event", "key", key, "actor_id", p.ActorID, "error", err)
	}

	if key == KnobConcurrency {
		if setter, ok := s.scheduler.(ConcurrencySetter); ok && setter != nil {
			setter.SetConcurrency(newVal)
		}
	}
	if key == KnobVerifyConcurrency {
		if setter, ok := s.verifyGate.(VerifyConcurrencySetter); ok && setter != nil {
			setter.SetLimit(newVal)
		}
	}
	if s.onKnobUpdated != nil {
		s.onKnobUpdated(key, newVal)
	}

	writeJSON(w, http.StatusOK, KnobState{
		Key:         spec.Key,
		Value:       newVal,
		Default:     spec.Default,
		Min:         spec.Min,
		Max:         spec.Max,
		Description: spec.Description,
		UpdatedBy:   p.ActorID,
		UpdatedAt:   &updatedAt,
	})
}
