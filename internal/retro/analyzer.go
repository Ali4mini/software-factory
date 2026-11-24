package retro

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/sandbox"
	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	// CategoryVerifyFailure identifies recurring deterministic verification failures.
	CategoryVerifyFailure = "verify_failure"
	// CategoryReviewRuleViolation identifies recurring prose-rule violations surfaced by code review.
	CategoryReviewRuleViolation = "review_rule_violation"
	// CategoryHumanRejection identifies recurring human PR rejections or reverts.
	CategoryHumanRejection = "human_rejection"
	// CategoryStepFailure identifies recurring agent/runtime step or run failures.
	CategoryStepFailure = "step_failure"
	// CategoryToolError identifies recurring MCP/plugin tool invocation errors.
	CategoryToolError = "tool_error"
	// CategoryLLMError identifies recurring LLM proxy errors, rate limits, or budget exhaustion.
	CategoryLLMError = "llm_error"
)

const (
	defaultWindow   = 7 * 24 * time.Hour
	maxSignatureLen = 512
	maxSampleLogs   = 5
	maxSampleLogLen = 400
)

// Cluster represents a deduplicated group of recurring failure or rule-violation
// signals across distinct runs.
type Cluster struct {
	PatternHash              string   `json:"pattern_hash"`
	Category                 string   `json:"category"`
	Signature                string   `json:"signature"`
	Occurrences              int      `json:"occurrences"`
	RunIDs                   []string `json:"run_ids"`
	SampleLogs               []string `json:"sample_logs"`
	PreferDeterministicCheck bool     `json:"prefer_deterministic_check"`
}

type observation struct {
	Category                 string
	Signature                string
	SampleLog                string
	PreferDeterministicCheck bool
}

type stepKey struct {
	runID  string
	stepID string
}

type signalPayload struct {
	Summary          string                     `json:"summary"`
	FailureReason    string                     `json:"failure_reason"`
	VerifySummary    string                     `json:"verify_summary"`
	ReviewSummary    string                     `json:"review_summary"`
	BlockingFindings []string                   `json:"blocking_findings"`
	Findings         []pluginhost.ReviewFinding `json:"findings"`
	FailedCheck      string                     `json:"failed_check"`
	Check            string                     `json:"check"`
	Step             string                     `json:"step"`
	Status           string                     `json:"status"`
	Passed           *bool                      `json:"passed"`
	Output           string                     `json:"output"`
	Error            string                     `json:"error"`
	Reason           string                     `json:"reason"`
	Message          string                     `json:"message"`
	Comment          string                     `json:"comment"`
	Rule             string                     `json:"rule"`
	Violation        string                     `json:"violation"`
	Plugin           string                     `json:"plugin"`
	Tool             string                     `json:"tool"`
	Provider         string                     `json:"provider"`
	Model            string                     `json:"model"`
	StatusCode       int                        `json:"status_code"`
}

var (
	reISO8601TS = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	reISODate   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	reClockTime = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(?:\.\d+)?\b`)
	reUUID      = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reFactoryID = regexp.MustCompile(`\b(?:run|step|art)-[a-zA-Z0-9_-]+\b`)
	reTempPath  = regexp.MustCompile(`(?:/tmp|/var/folders|/var/tmp)/[^\s:'"\]\)]+`)
	reHexAddr   = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
	reFileLine  = regexp.MustCompile(`(\.[a-zA-Z0-9]{1,10}):\d+(?::\d+)?`)
	reLineCol   = regexp.MustCompile(`:\d+:\d+`)
	reLineWord  = regexp.MustCompile(`(?i)\blines?\s+\d+(?:\s*[-–]\s*\d+)?(?:\s*,?\s*col(?:umn)?\s*\d+)?`)
	rePRRef     = regexp.MustCompile(`(?i)\b(pr|issue)\s*#\d+`)
	reDuration  = regexp.MustCompile(`\(\d+(?:\.\d+)?\s*(?:ns|us|µs|ms|s|m|h)\)`)
	reTierRound = regexp.MustCompile(`(?i)\b(tier|round)\s+\d+`)
	reSpaces    = regexp.MustCompile(`[ \t]+`)
)

// Analyze queries recent failure, retry, review-finding, and human-rejection signals
// from st within window, normalizes them into deterministic pattern clusters,
// deduplicates occurrences per distinct run, filters clusters with fewer than
// minOccurrences runs or already present in retro_actions, and returns clusters
// ordered by Occurrences descending then PatternHash ascending.
func Analyze(ctx context.Context, st *store.Store, window time.Duration, minOccurrences int) ([]Cluster, error) {
	if st == nil {
		return nil, errors.New("retro: store is nil")
	}
	if window <= 0 {
		window = defaultWindow
	}
	if minOccurrences < 1 {
		minOccurrences = 1
	}

	since := time.Now().UTC().Add(-window)
	signals, err := st.QueryRetroSignals(ctx, since)
	if err != nil {
		return nil, fmt.Errorf("retro: query signals: %w", err)
	}

	// Correlate step signals and step-linked events so one failing step does not
	// produce duplicate clusters from both its step row and its step_finished event.
	stepSignals := make(map[stepKey][]store.RetroSignal)
	var stepKeysOrder []stepKey
	var standaloneEvents []store.RetroSignal
	var runSignals []store.RetroSignal

	for _, sig := range signals {
		if strings.TrimSpace(sig.RunID) == "" {
			continue
		}
		switch sig.Source {
		case "step":
			k := stepKey{runID: sig.RunID, stepID: sig.StepID}
			if _, exists := stepSignals[k]; !exists {
				stepKeysOrder = append(stepKeysOrder, k)
			}
			stepSignals[k] = append(stepSignals[k], sig)
		case "event":
			if strings.TrimSpace(sig.StepID) != "" {
				k := stepKey{runID: sig.RunID, stepID: sig.StepID}
				if _, exists := stepSignals[k]; !exists {
					stepKeysOrder = append(stepKeysOrder, k)
				}
				stepSignals[k] = append(stepSignals[k], sig)
			} else {
				standaloneEvents = append(standaloneEvents, sig)
			}
		case "run":
			runSignals = append(runSignals, sig)
		}
	}

	type clusterAcc struct {
		cluster Cluster
		runSet  map[string]struct{}
		logSet  map[string]struct{}
	}
	byHash := make(map[string]*clusterAcc)
	runsWithStepSignals := make(map[string]bool)

	addObservation := func(runID string, obs observation) {
		if strings.TrimSpace(obs.Signature) == "" || strings.TrimSpace(obs.Category) == "" {
			return
		}
		hash := ComputePatternHash(obs.Category, obs.Signature)
		acc, ok := byHash[hash]
		if !ok {
			acc = &clusterAcc{
				cluster: Cluster{
					PatternHash:              hash,
					Category:                 obs.Category,
					Signature:                obs.Signature,
					PreferDeterministicCheck: obs.PreferDeterministicCheck,
				},
				runSet: make(map[string]struct{}),
				logSet: make(map[string]struct{}),
			}
			byHash[hash] = acc
		}
		if obs.PreferDeterministicCheck {
			acc.cluster.PreferDeterministicCheck = true
		}
		acc.runSet[runID] = struct{}{}

		sample := truncateString(strings.TrimSpace(obs.SampleLog), maxSampleLogLen)
		if sample != "" {
			if _, seen := acc.logSet[sample]; !seen && len(acc.cluster.SampleLogs) < maxSampleLogs {
				acc.logSet[sample] = struct{}{}
				acc.cluster.SampleLogs = append(acc.cluster.SampleLogs, sample)
			}
		}
	}

	// 1. Extract observations from correlated step + step-event groups.
	for _, k := range stepKeysOrder {
		group := stepSignals[k]
		observations := extractStepGroupObservations(group)
		if len(observations) > 0 {
			runsWithStepSignals[k.runID] = true
		}
		for _, obs := range observations {
			addObservation(k.runID, obs)
		}
	}

	// 2. Extract observations from standalone events (without step_id).
	for _, ev := range standaloneEvents {
		observations := extractStandaloneEventObservations(ev, runsWithStepSignals[ev.RunID])
		for _, obs := range observations {
			addObservation(ev.RunID, obs)
		}
	}

	// 3. Extract observations from run-level fallback signals.
	for _, rs := range runSignals {
		if runsWithStepSignals[rs.RunID] {
			continue
		}
		obs := observation{
			Category:  CategoryHumanRejection,
			Signature: fmt.Sprintf("human_rejection: run %s", NormalizeSignature(rs.Status)),
			SampleLog: fmt.Sprintf("run %s status=%s step=%s", rs.RunID, rs.Status, rs.StepName),
		}
		addObservation(rs.RunID, obs)
	}

	// 4. Filter by minOccurrences and skip patterns already acted upon in retro_actions.
	clusters := make([]Cluster, 0, len(byHash))
	for hash, acc := range byHash {
		occ := len(acc.runSet)
		if occ < minOccurrences {
			continue
		}
		acted, err := st.HasRetroAction(ctx, hash)
		if err != nil {
			return nil, fmt.Errorf("retro: check acted pattern %s: %w", hash, err)
		}
		if acted {
			continue
		}
		runIDs := make([]string, 0, occ)
		for rid := range acc.runSet {
			runIDs = append(runIDs, rid)
		}
		sort.Strings(runIDs)

		acc.cluster.Occurrences = occ
		acc.cluster.RunIDs = runIDs
		if acc.cluster.SampleLogs == nil {
			acc.cluster.SampleLogs = []string{}
		}
		clusters = append(clusters, acc.cluster)
	}

	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].Occurrences != clusters[j].Occurrences {
			return clusters[i].Occurrences > clusters[j].Occurrences
		}
		return clusters[i].PatternHash < clusters[j].PatternHash
	})

	return clusters, nil
}

// ComputePatternHash returns the deterministic SHA-256 hex digest for a (category, signature) pair.
func ComputePatternHash(category, signature string) string {
	sum := sha256.Sum256([]byte(category + "\n" + signature))
	return hex.EncodeToString(sum[:])
}

// NormalizeSignature strips volatile run-specific tokens (timestamps, ISO dates,
// line/column numbers, hex memory addresses, run/step/artifact IDs, temp paths,
// and durations) so identical underlying issues normalize to the same string.
func NormalizeSignature(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	s = reISO8601TS.ReplaceAllString(s, "<ts>")
	s = reISODate.ReplaceAllString(s, "<date>")
	s = reClockTime.ReplaceAllString(s, "<time>")
	s = reUUID.ReplaceAllString(s, "<uuid>")
	s = reFactoryID.ReplaceAllString(s, "<id>")
	s = reTempPath.ReplaceAllString(s, "/tmp/<path>")
	s = reHexAddr.ReplaceAllString(s, "<hex>")
	s = reFileLine.ReplaceAllString(s, "$1")
	s = reLineCol.ReplaceAllString(s, "")
	s = reLineWord.ReplaceAllString(s, "line <n>")
	s = rePRRef.ReplaceAllStringFunc(s, func(match string) string {
		if strings.HasPrefix(strings.ToLower(match), "issue") {
			return "issue #<n>"
		}
		return "PR #<n>"
	})
	s = reDuration.ReplaceAllString(s, "(<dur>)")
	s = reTierRound.ReplaceAllStringFunc(s, func(match string) string {
		if strings.HasPrefix(strings.ToLower(match), "tier") {
			return "tier <n>"
		}
		return "round <n>"
	})

	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		line = reSpaces.ReplaceAllString(strings.TrimSpace(line), " ")
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	return truncateString(strings.Join(cleaned, "\n"), maxSignatureLen)
}

func extractStepGroupObservations(group []store.RetroSignal) []observation {
	var (
		stepName      string
		stepStatus    string
		hasFailedStep bool
		stepPayload   signalPayload
		eventPayloads []signalPayload
		eventTypes    []string
		artifactKind  string
		artifactPath  string
		artifactMeta  signalPayload
	)

	for _, sig := range group {
		if sig.ArtifactKind != "" && artifactKind == "" {
			artifactKind = sig.ArtifactKind
			artifactPath = sig.ArtifactPath
			_ = json.Unmarshal([]byte(sig.ArtifactMeta), &artifactMeta)
		}
		if sig.Source == "step" {
			stepName = strings.ToLower(strings.TrimSpace(sig.StepName))
			stepStatus = strings.ToLower(strings.TrimSpace(sig.Status))
			if stepStatus == "failed" {
				hasFailedStep = true
			}
			_ = json.Unmarshal([]byte(sig.PayloadJSON), &stepPayload)
		} else if sig.Source == "event" {
			eventTypes = append(eventTypes, strings.ToLower(strings.TrimSpace(sig.EventType)))
			var ep signalPayload
			_ = json.Unmarshal([]byte(sig.PayloadJSON), &ep)
			if stepName == "" && ep.Step != "" {
				stepName = strings.ToLower(strings.TrimSpace(ep.Step))
			}
			eventPayloads = append(eventPayloads, ep)
		}
	}

	// Merge findings/check/failure info from step, events, and linked artifact.
	checkName := firstNonEmpty(stepPayload.FailedCheck, stepPayload.Check, artifactMeta.FailedCheck)
	for _, ep := range eventPayloads {
		if checkName == "" {
			checkName = firstNonEmpty(ep.FailedCheck, ep.Check)
		}
	}

	// Read linked artifact content if present on disk (best-effort).
	var (
		verifyReport *sandbox.VerifyReport
		reviewReport *pluginhost.AgentRunResult
	)
	if artifactPath != "" {
		if raw, err := os.ReadFile(artifactPath); err == nil {
			switch artifactKind {
			case "verify_log":
				var vr sandbox.VerifyReport
				if json.Unmarshal(raw, &vr) == nil {
					verifyReport = &vr
				}
			case "review_report":
				var rr pluginhost.AgentRunResult
				if json.Unmarshal(raw, &rr) == nil {
					reviewReport = &rr
				}
			}
		}
	}

	// Collect review findings from artifact, step, and events.
	var findings []pluginhost.ReviewFinding
	var blockingStrings []string
	var ruleText string
	if reviewReport != nil {
		findings = append(findings, reviewReport.Findings...)
		blockingStrings = append(blockingStrings, reviewReport.BlockingFindings...)
	}
	findings = append(findings, stepPayload.Findings...)
	blockingStrings = append(blockingStrings, stepPayload.BlockingFindings...)
	ruleText = firstNonEmpty(stepPayload.Rule, stepPayload.Violation)
	for _, ep := range eventPayloads {
		findings = append(findings, ep.Findings...)
		blockingStrings = append(blockingStrings, ep.BlockingFindings...)
		if ruleText == "" {
			ruleText = firstNonEmpty(ep.Rule, ep.Violation)
		}
	}

	// If this is a review step (or has review findings / review_rejected event), emit review rule observations.
	isReview := stepName == "review" ||
		artifactKind == "review_report" ||
		containsAny(eventTypes, "review_rejected", "review_completed", "review_failed") ||
		len(findings) > 0 ||
		len(blockingStrings) > 0 ||
		ruleText != ""

	if isReview {
		if obs := buildReviewObservations(findings, blockingStrings, ruleText, firstNonEmpty(stepPayload.FailureReason, stepPayload.ReviewSummary, stepPayload.Summary)); len(obs) > 0 {
			return obs
		}
		if hasFailedStep {
			raw := firstNonEmpty(stepPayload.FailureReason, stepPayload.Summary, "review step failed")
			return []observation{{
				Category:                 CategoryReviewRuleViolation,
				Signature:                "review: " + NormalizeSignature(raw),
				SampleLog:                raw,
				PreferDeterministicCheck: true,
			}}
		}
		return nil
	}

	// Check if this is a verify step or verify failure event.
	isVerify := stepName == "verify" ||
		artifactKind == "verify_log" ||
		containsAny(eventTypes, "verify_failed", "verify_failure") ||
		checkName != ""

	if isVerify {
		if !hasFailedStep && !containsAnyFailureEvent(eventTypes, eventPayloads) && (verifyReport == nil || verifyReport.Passed) {
			return nil
		}
		return []observation{buildVerifyObservation(checkName, stepPayload, eventPayloads, verifyReport)}
	}

	// Check if any event in this step group is a human rejection.
	if containsAny(eventTypes, "human_rejection", "human_rejected", "human_revert", "pr_rejected", "pr_reverted", "run_reverted", "run_rejected") {
		raw := firstNonEmpty(stepPayload.Reason, stepPayload.Message, stepPayload.Comment, stepPayload.Summary)
		for _, ep := range eventPayloads {
			if raw == "" {
				raw = firstNonEmpty(ep.Reason, ep.Message, ep.Comment, ep.Summary)
			}
		}
		if raw == "" {
			raw = "human rejection"
		}
		return []observation{{
			Category:  CategoryHumanRejection,
			Signature: "human_rejection: " + NormalizeSignature(raw),
			SampleLog: raw,
		}}
	}

	// Generic failed step (e.g. spec, build, release). Ignore completed retry steps that have no failure reason.
	if !hasFailedStep && !containsAnyFailureEvent(eventTypes, eventPayloads) {
		return nil
	}

	rawReason := firstNonEmpty(stepPayload.FailureReason, stepPayload.Error, stepPayload.Reason, stepPayload.Summary)
	for _, ep := range eventPayloads {
		if rawReason == "" {
			rawReason = firstNonEmpty(ep.FailureReason, ep.Error, ep.Reason, ep.Summary)
		}
	}
	if rawReason == "" {
		rawReason = fmt.Sprintf("%s step failed", stepName)
	}
	name := stepName
	if name == "" {
		name = "unknown"
	}
	return []observation{{
		Category:  CategoryStepFailure,
		Signature: fmt.Sprintf("step(%s): %s", name, NormalizeSignature(rawReason)),
		SampleLog: rawReason,
	}}
}

func extractStandaloneEventObservations(ev store.RetroSignal, runHasStepSignals bool) []observation {
	et := strings.ToLower(strings.TrimSpace(ev.EventType))
	var payload signalPayload
	_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)

	switch et {
	case "human_rejection", "human_rejected", "human_revert", "pr_rejected", "pr_reverted", "run_reverted", "run_rejected":
		raw := firstNonEmpty(payload.Reason, payload.Message, payload.Comment, payload.Summary, et)
		return []observation{{
			Category:  CategoryHumanRejection,
			Signature: "human_rejection: " + NormalizeSignature(raw),
			SampleLog: raw,
		}}

	case "review_rejected", "review_failed", "review_completed":
		obs := buildReviewObservations(
			payload.Findings,
			payload.BlockingFindings,
			firstNonEmpty(payload.Rule, payload.Violation),
			firstNonEmpty(payload.Reason, payload.FailureReason, payload.Message, payload.Summary),
		)
		if len(obs) > 0 {
			return obs
		}
		if et == "review_rejected" || et == "review_failed" || strings.EqualFold(payload.Status, "failed") || strings.EqualFold(payload.Status, "rejected") {
			raw := firstNonEmpty(payload.Reason, payload.FailureReason, payload.Summary, et)
			return []observation{{
				Category:                 CategoryReviewRuleViolation,
				Signature:                "review: " + NormalizeSignature(raw),
				SampleLog:                raw,
				PreferDeterministicCheck: true,
			}}
		}
		return nil

	case "verify_failed", "verify_failure", "verify_completed":
		if et == "verify_completed" && (payload.Passed == nil || *payload.Passed) && !strings.EqualFold(payload.Status, "failed") {
			return nil
		}
		checkName := firstNonEmpty(payload.FailedCheck, payload.Check)
		return []observation{buildVerifyObservation(checkName, signalPayload{}, []signalPayload{payload}, nil)}

	case "step_finished":
		if strings.EqualFold(payload.Step, "verify") {
			checkName := firstNonEmpty(payload.FailedCheck, payload.Check)
			return []observation{buildVerifyObservation(checkName, signalPayload{}, []signalPayload{payload}, nil)}
		}
		if strings.EqualFold(payload.Step, "review") {
			if obs := buildReviewObservations(payload.Findings, payload.BlockingFindings, firstNonEmpty(payload.Rule, payload.Violation), payload.Summary); len(obs) > 0 {
				return obs
			}
		}
		raw := firstNonEmpty(payload.FailureReason, payload.Error, payload.Reason, payload.Summary, "step failed")
		stepName := firstNonEmpty(payload.Step, "unknown")
		return []observation{{
			Category:  CategoryStepFailure,
			Signature: fmt.Sprintf("step(%s): %s", strings.ToLower(stepName), NormalizeSignature(raw)),
			SampleLog: raw,
		}}

	case "run_failed":
		raw := firstNonEmpty(payload.Reason, payload.FailureReason, payload.Error, payload.Summary, "run failed")
		if runHasStepSignals && strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "exhausted ") {
			return nil
		}
		return []observation{{
			Category:  CategoryStepFailure,
			Signature: "step(run): " + NormalizeSignature(raw),
			SampleLog: raw,
		}}

	case "tier_escalated":
		if runHasStepSignals {
			return nil
		}
		raw := firstNonEmpty(payload.Reason, payload.Summary, "tier escalated")
		return []observation{{
			Category:  CategoryStepFailure,
			Signature: "step(escalation): " + NormalizeSignature(raw),
			SampleLog: raw,
		}}

	case "auto_merge_incomplete":
		return []observation{{
			Category:  CategoryStepFailure,
			Signature: "step(release): auto_merge_incomplete",
			SampleLog: ev.PayloadJSON,
		}}

	case "tool_called":
		if !strings.EqualFold(payload.Status, "error") && !strings.EqualFold(payload.Status, "failed") && strings.TrimSpace(payload.Error) == "" {
			return nil
		}
		target := strings.TrimSpace(payload.Plugin)
		if t := strings.TrimSpace(payload.Tool); t != "" {
			if target != "" {
				target += "/" + t
			} else {
				target = t
			}
		}
		if target == "" {
			target = "unknown"
		}
		raw := firstNonEmpty(payload.Error, payload.Message, payload.Reason, "tool call failed")
		return []observation{{
			Category:  CategoryToolError,
			Signature: fmt.Sprintf("tool(%s): %s", strings.ToLower(target), NormalizeSignature(raw)),
			SampleLog: raw,
		}}

	case "llm_request_error", "llm_rate_limited", "llm_budget_exceeded":
		target := strings.TrimSpace(payload.Provider)
		if m := strings.TrimSpace(payload.Model); m != "" {
			if target != "" {
				target += "/" + m
			} else {
				target = m
			}
		}
		if target == "" {
			target = "unknown"
		}
		raw := firstNonEmpty(payload.Error, payload.Message, payload.Reason, et)
		if payload.StatusCode > 0 {
			raw = fmt.Sprintf("HTTP %d: %s", payload.StatusCode, raw)
		}
		return []observation{{
			Category:  CategoryLLMError,
			Signature: fmt.Sprintf("llm(%s): %s", strings.ToLower(target), NormalizeSignature(raw)),
			SampleLog: raw,
		}}

	default:
		if strings.Contains(et, "reject") || strings.Contains(et, "revert") {
			raw := firstNonEmpty(payload.Reason, payload.Message, payload.Summary, et)
			return []observation{{
				Category:  CategoryHumanRejection,
				Signature: "human_rejection: " + NormalizeSignature(raw),
				SampleLog: raw,
			}}
		}
		raw := firstNonEmpty(payload.Reason, payload.FailureReason, payload.Error, payload.Message, payload.Summary, et)
		return []observation{{
			Category:  CategoryStepFailure,
			Signature: fmt.Sprintf("step(%s): %s", et, NormalizeSignature(raw)),
			SampleLog: raw,
		}}
	}
}

func buildVerifyObservation(checkName string, stepP signalPayload, eventPs []signalPayload, rep *sandbox.VerifyReport) observation {
	var rawOutput string
	if rep != nil {
		if checkName == "" {
			checkName = strings.TrimSpace(rep.FailedCheck)
		}
		for _, chk := range rep.Checks {
			if !chk.Passed {
				if checkName == "" {
					checkName = strings.TrimSpace(chk.Name)
				}
				rawOutput = firstNonEmpty(chk.Output, chk.Command)
				break
			}
		}
	}

	if rawOutput == "" {
		rawOutput = firstNonEmpty(stepP.FailureReason, stepP.Output, stepP.Error, stepP.Reason)
	}
	for _, ep := range eventPs {
		if rawOutput == "" {
			rawOutput = firstNonEmpty(ep.FailureReason, ep.Output, ep.Error, ep.Reason, ep.Summary)
		}
	}

	if checkName == "" {
		checkName = extractVerifyCheckName(rawOutput)
	}
	if checkName == "" {
		checkName = "verify"
	}
	checkName = strings.ToLower(strings.TrimSpace(checkName))

	detail := stripVerifyBoilerplate(rawOutput, checkName)
	normDetail := NormalizeSignature(detail)

	var sig string
	if normDetail != "" {
		sig = fmt.Sprintf("verify(%s): %s", checkName, normDetail)
	} else {
		sig = fmt.Sprintf("verify(%s): failed", checkName)
	}

	sample := firstNonEmpty(rawOutput, stepP.VerifySummary, fmt.Sprintf("verify(%s) failed", checkName))
	return observation{
		Category:                 CategoryVerifyFailure,
		Signature:                sig,
		SampleLog:                sample,
		PreferDeterministicCheck: true,
	}
}

func buildReviewObservations(findings []pluginhost.ReviewFinding, blocking []string, ruleText, fallback string) []observation {
	var obs []observation
	seenSigs := make(map[string]struct{})

	add := func(sig, sample string) {
		if sig == "" {
			return
		}
		if _, ok := seenSigs[sig]; ok {
			return
		}
		seenSigs[sig] = struct{}{}
		obs = append(obs, observation{
			Category:                 CategoryReviewRuleViolation,
			Signature:                sig,
			SampleLog:                sample,
			PreferDeterministicCheck: true,
		})
	}

	for _, f := range findings {
		rule := strings.TrimSpace(f.Rule)
		msg := strings.TrimSpace(f.Message)
		if rule == "" && msg == "" {
			continue
		}
		var sig string
		switch {
		case rule != "" && isGenericDocRule(rule) && msg != "":
			sig = fmt.Sprintf("review_rule: %s: %s", NormalizeSignature(rule), NormalizeSignature(msg))
		case rule != "":
			sig = "review_rule: " + NormalizeSignature(rule)
		default:
			sig = "review_finding: " + NormalizeSignature(msg)
		}
		sample := formatReviewSample(f)
		add(sig, sample)
	}

	// Only use blocking strings when structured findings were absent (since reviewer plugin
	// populates both Findings and formatted BlockingFindings from the same items).
	if len(obs) == 0 {
		if strings.TrimSpace(ruleText) != "" {
			sig := "review_rule: " + NormalizeSignature(ruleText)
			sample := firstNonEmpty(fallback, ruleText)
			add(sig, sample)
		}
		for _, b := range blocking {
			b = strings.TrimSpace(b)
			if b == "" {
				continue
			}
			add("review_finding: "+NormalizeSignature(b), b)
		}
	}

	return obs
}

func isGenericDocRule(rule string) bool {
	lower := strings.ToLower(strings.TrimSpace(rule))
	return lower == "agents.md" || lower == "claude.md" || lower == "project_rules"
}

func formatReviewSample(f pluginhost.ReviewFinding) string {
	var parts []string
	if f.Rule != "" {
		parts = append(parts, "["+f.Rule+"]")
	}
	if f.File != "" && f.Line > 0 {
		parts = append(parts, fmt.Sprintf("%s:%d:", f.File, f.Line))
	} else if f.File != "" {
		parts = append(parts, f.File+":")
	}
	if f.Message != "" {
		parts = append(parts, f.Message)
	}
	return strings.Join(parts, " ")
}

func extractVerifyCheckName(raw string) string {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "verify(") {
		if end := strings.IndexByte(lower, ')'); end > len("verify(") {
			return strings.TrimSpace(raw[len("verify("):end])
		}
	}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(trimmed), "check=") {
			rest := strings.TrimPrefix(trimmed[6:], "")
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return ""
}

func stripVerifyBoilerplate(raw, checkName string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var kept []string
	headerPrefix := fmt.Sprintf("verify(%s) failed:", strings.ToLower(checkName))
	checkPrefix := fmt.Sprintf("check=%s ", strings.ToLower(checkName))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if trimmed == "" {
			continue
		}
		if lower == headerPrefix || lower == "verify failed:" {
			continue
		}
		if strings.HasPrefix(lower, checkPrefix) && strings.Contains(lower, "exit=") {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, "\n")
}

func containsAny(haystack []string, needles ...string) bool {
	for _, h := range haystack {
		for _, n := range needles {
			if h == n {
				return true
			}
		}
	}
	return false
}

func containsAnyFailureEvent(eventTypes []string, payloads []signalPayload) bool {
	for _, et := range eventTypes {
		if strings.Contains(et, "fail") || strings.Contains(et, "reject") || strings.Contains(et, "revert") {
			return true
		}
	}
	for _, p := range payloads {
		st := strings.ToLower(strings.TrimSpace(p.Status))
		if st == "failed" || st == "rejected" || (p.Passed != nil && !*p.Passed) || p.FailedCheck != "" {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func truncateString(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return strings.TrimSpace(s[:maxLen])
}
