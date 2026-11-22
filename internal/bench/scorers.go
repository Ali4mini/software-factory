package bench

import (
	"math"
)

// ScoreResult holds a normalized [0.0, 1.0] role score and role-specific evaluation metrics.
type ScoreResult struct {
	Score   float64        `json:"score"`
	Metrics map[string]any `json:"metrics"`
}

// CoderInput captures deterministic verification, iteration, latency, and cost metrics for a coding run.
type CoderInput struct {
	VerifyPassed     bool    `json:"verify_passed"`
	Rounds           int     `json:"rounds"`
	MaxRounds        int     `json:"max_rounds"`
	DurationMS       int64   `json:"duration_ms"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	TokensIn         int     `json:"tokens_in"`
	TokensOut        int     `json:"tokens_out"`
}

// ScoreCoder evaluates a coder candidate on deterministic verify pass, round efficiency,
// latency, and cost. A zero cost (subscription OAuth harness) is treated neutrally via
// weight renormalization rather than distorting the composite score.
func ScoreCoder(in CoderInput) ScoreResult {
	maxRounds := in.MaxRounds
	if maxRounds <= 0 {
		maxRounds = 2
	}
	rounds := in.Rounds
	if rounds < 0 {
		rounds = 0
	}

	var roundEff float64
	if in.VerifyPassed {
		if rounds <= 1 {
			roundEff = 1.0
		} else {
			roundEff = clamp01(1.0 - float64(rounds-1)/float64(maxRounds))
		}
	}

	durationMS := in.DurationMS
	if durationMS < 0 {
		durationMS = 0
	}
	latencyScore := clamp01(1.0 / (1.0 + float64(durationMS)/60000.0))

	costUSD := in.EstimatedCostUSD
	if costUSD < 0 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
		costUSD = 0
	}
	costNeutral := costUSD == 0

	var costScore float64
	if !costNeutral {
		costScore = clamp01(1.0 / (1.0 + costUSD/0.25))
	}

	var score float64
	if in.VerifyPassed {
		const (
			wPass    = 0.60
			wRounds  = 0.20
			wLatency = 0.10
			wCost    = 0.10
		)
		if costNeutral {
			score = clamp01((wPass + wRounds*roundEff + wLatency*latencyScore) / (wPass + wRounds + wLatency))
		} else {
			score = clamp01(wPass + wRounds*roundEff + wLatency*latencyScore + wCost*costScore)
		}
	}

	metrics := map[string]any{
		"verify_passed":      in.VerifyPassed,
		"rounds":             rounds,
		"max_rounds":         maxRounds,
		"round_efficiency":   round4(roundEff),
		"duration_ms":        durationMS,
		"latency_score":      round4(latencyScore),
		"estimated_cost_usd": costUSD,
		"cost_neutral":       costNeutral,
		"tokens_in":          max(0, in.TokensIn),
		"tokens_out":         max(0, in.TokensOut),
	}
	if !costNeutral {
		metrics["cost_score"] = round4(costScore)
	}

	return ScoreResult{
		Score:   round4(score),
		Metrics: metrics,
	}
}

// ReviewerInput captures confusion-matrix counts or binary blocking predictions against
// ground-truth blocking/reverted PR outcomes.
type ReviewerInput struct {
	TruePositives     int      `json:"true_positives"`
	FalsePositives    int      `json:"false_positives"`
	FalseNegatives    int      `json:"false_negatives"`
	TrueNegatives     int      `json:"true_negatives"`
	ExpectedBlocking  *bool    `json:"expected_blocking,omitempty"`
	PredictedBlocking *bool    `json:"predicted_blocking,omitempty"`
	ExpectedFindings  []string `json:"expected_findings,omitempty"`
	PredictedFindings []string `json:"predicted_findings,omitempty"`
}

// ScoreReviewer evaluates a reviewer candidate using precision, recall, F1, and accuracy
// against known blocking or reverted PR ground truth.
func ScoreReviewer(in ReviewerInput) ScoreResult {
	tp := max(0, in.TruePositives)
	fp := max(0, in.FalsePositives)
	fn := max(0, in.FalseNegatives)
	tn := max(0, in.TrueNegatives)

	if tp+fp+fn+tn == 0 && in.ExpectedBlocking != nil && in.PredictedBlocking != nil {
		exp := *in.ExpectedBlocking
		pred := *in.PredictedBlocking
		switch {
		case exp && pred:
			tp = 1
		case !exp && pred:
			fp = 1
		case exp && !pred:
			fn = 1
		default:
			tn = 1
		}
	}

	total := tp + fp + fn + tn
	var precision, recall, f1, accuracy float64

	if total > 0 {
		accuracy = float64(tp+tn) / float64(total)
	}

	switch {
	case tp == 0 && fp == 0 && fn == 0 && tn > 0:
		precision = 1.0
		recall = 1.0
		f1 = 1.0
	default:
		if tp+fp > 0 {
			precision = float64(tp) / float64(tp+fp)
		}
		if tp+fn > 0 {
			recall = float64(tp) / float64(tp+fn)
		}
		if precision+recall > 0 {
			f1 = (2.0 * precision * recall) / (precision + recall)
		}
	}

	score := clamp01(0.85*f1 + 0.15*accuracy)

	metrics := map[string]any{
		"precision":       round4(precision),
		"recall":          round4(recall),
		"f1":              round4(f1),
		"accuracy":        round4(accuracy),
		"true_positives":  tp,
		"false_positives": fp,
		"false_negatives": fn,
		"true_negatives":  tn,
	}
	if len(in.ExpectedFindings) > 0 || len(in.PredictedFindings) > 0 {
		metrics["expected_findings_count"] = len(in.ExpectedFindings)
		metrics["predicted_findings_count"] = len(in.PredictedFindings)
	}

	return ScoreResult{
		Score:   round4(score),
		Metrics: metrics,
	}
}

// PlannerInput captures structured spec validity, completeness, and downstream build correlation.
type PlannerInput struct {
	SpecValid        bool `json:"spec_valid"`
	CriteriaCount    int  `json:"criteria_count"`
	FilesIdentified  int  `json:"files_identified"`
	DownstreamPassed bool `json:"downstream_passed"`
	QuestionsAsked   int  `json:"questions_asked,omitempty"`
}

// ScorePlanner evaluates a planner candidate on spec structure validity, acceptance criteria
// and file scope completeness, and downstream verification/merge correlation.
func ScorePlanner(in PlannerInput) ScoreResult {
	criteriaCount := max(0, in.CriteriaCount)
	filesCount := max(0, in.FilesIdentified)

	criteriaCompleteness := clamp01(float64(min(criteriaCount, 3)) / 3.0)
	fileCompleteness := clamp01(float64(min(filesCount, 2)) / 2.0)

	var downstream float64
	if in.DownstreamPassed {
		downstream = 1.0
	}

	var score float64
	if in.SpecValid {
		score = clamp01(0.35 + 0.20*criteriaCompleteness + 0.15*fileCompleteness + 0.30*downstream)
	}

	metrics := map[string]any{
		"spec_valid":              in.SpecValid,
		"criteria_count":          criteriaCount,
		"files_identified":        filesCount,
		"downstream_passed":       in.DownstreamPassed,
		"criteria_completeness":   round4(criteriaCompleteness),
		"file_scope_completeness": round4(fileCompleteness),
	}
	if in.QuestionsAsked > 0 {
		metrics["questions_asked"] = in.QuestionsAsked
	}

	return ScoreResult{
		Score:   round4(score),
		Metrics: metrics,
	}
}

// RetroInput captures cluster classification quality and safety guardrail adherence for retro runs.
type RetroInput struct {
	ActionableProposals int `json:"actionable_proposals"`
	TotalClusters       int `json:"total_clusters"`
	GuardrailViolations int `json:"guardrail_violations"`
	CoreRepoPRAttempts  int `json:"core_repo_pr_attempts,omitempty"`
	InvalidPatches      int `json:"invalid_patches,omitempty"`
}

// ScoreRetro evaluates a retrospective agent candidate on actionable cluster classification
// while heavily penalizing guardrail violations such as hallucinated core-repo PRs or invalid patches.
func ScoreRetro(in RetroInput) ScoreResult {
	actionable := max(0, in.ActionableProposals)
	totalClusters := max(0, in.TotalClusters)
	violations := max(0, in.GuardrailViolations) + max(0, in.CoreRepoPRAttempts) + max(0, in.InvalidPatches)

	var actionableRate float64
	if totalClusters > 0 {
		actionableRate = clamp01(float64(actionable) / float64(totalClusters))
	}

	penalty := clamp01(float64(violations) * 0.50)
	score := clamp01(actionableRate - penalty)

	metrics := map[string]any{
		"actionable_proposals": actionable,
		"total_clusters":       totalClusters,
		"actionable_rate":      round4(actionableRate),
		"guardrail_violations": violations,
		"guardrail_penalty":    round4(penalty),
	}

	return ScoreResult{
		Score:   round4(score),
		Metrics: metrics,
	}
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
