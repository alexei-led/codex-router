package cost

import (
	"math"

	"github.com/alexei-led/codex-router/internal/config"
)

// ConsultantPreviewInput describes the fields needed to compare a model hop
// with tool-less advice and reading that advice on the incumbent model.
type ConsultantPreviewInput struct {
	WarmCurrent     bool
	NormalUpgrade   bool
	Stronger        bool
	Compatible      bool
	Manual          bool
	Pinned          bool
	Fallback        bool
	ContextTokens   int
	CurrentWarm     int
	TargetWarm      int
	SwitchCostUSD   *float64
	CurrentPrice    config.Price
	TargetPrice     config.Price
	AdviserPrice    config.Price
	PacketChars     int
	MaxOutputTokens int
	MaxUSD          float64
}

// ConsultantPreview reports whether consulting costs less than the estimate
// for switching models, together with the input price components.
type ConsultantPreview struct {
	Eligible           bool
	Estimated          bool
	Reason             string
	SwitchIncrementUSD float64
	AdviceUSD          float64
	IngestionUSD       float64
	TotalUSD           float64
}

// EstimateConsultantPreview compares the incremental input cost of a model
// hop with capped advice and reading that advice on the incumbent. Prices are
// estimates only and exclude provider-specific discounts and service tiers.
func EstimateConsultantPreview(in ConsultantPreviewInput) ConsultantPreview {
	switch {
	case in.Manual:
		return ConsultantPreview{Reason: "manual route"}
	case in.Pinned:
		return ConsultantPreview{Reason: "pinned turn"}
	case in.Fallback:
		return ConsultantPreview{Reason: "fallback route"}
	case !in.NormalUpgrade || !in.Stronger:
		return ConsultantPreview{Reason: "no verified stronger destination"}
	case !in.Compatible:
		return ConsultantPreview{Reason: "incompatible destination"}
	case !in.WarmCurrent:
		return ConsultantPreview{Reason: "current model cache is cold"}
	case !completePrice(in.CurrentPrice, in.ContextTokens) || !completePrice(in.TargetPrice, in.ContextTokens) || !completeAdvicePrice(in.AdviserPrice, in.PacketChars*4/3+512):
		return ConsultantPreview{Reason: "price is unknown"}
	case in.ContextTokens <= 0 || in.PacketChars <= 0 || in.MaxOutputTokens <= 0 || in.MaxUSD <= 0:
		return ConsultantPreview{Reason: "request estimate is incomplete"}
	}
	switchCost := 0.0
	if in.SwitchCostUSD != nil {
		switchCost = *in.SwitchCostUSD
	} else {
		current := modelInputCost(in.ContextTokens, in.CurrentWarm, in.CurrentPrice)
		target := modelInputCost(in.ContextTokens, in.TargetWarm, in.TargetPrice)
		switchCost = target - current
	}
	inputTokens := int(math.Ceil(float64(in.PacketChars*4)/3)) + 512
	adviceCost := tokenCost(inputTokens, in.MaxOutputTokens, in.AdviserPrice)
	ingestion := float64(in.MaxOutputTokens) * in.CurrentPrice.Input / 1e6
	total := adviceCost + ingestion
	preview := ConsultantPreview{Estimated: true, SwitchIncrementUSD: switchCost, AdviceUSD: adviceCost, IngestionUSD: ingestion, TotalUSD: total}
	switch {
	case switchCost <= 0:
		preview.Reason = "switch has no estimated cache premium"
	case total > in.MaxUSD:
		preview.Reason = "advice exceeds configured cost limit"
	case total >= switchCost:
		preview.Reason = "advice and ingestion cost at least as much as switching"
	default:
		preview.Eligible = true
		preview.Reason = "advice costs less than the estimated switch"
	}
	return preview
}

func completePrice(p config.Price, tokens int) bool {
	if p.LongContextThreshold > 0 && tokens > p.LongContextThreshold {
		return p.LongInput > 0 && p.LongCachedInput > 0 && p.LongOutput > 0
	}
	return p.Input > 0 && p.CachedInput > 0 && p.Output > 0
}

func completeAdvicePrice(p config.Price, inputTokens int) bool {
	if p.LongContextThreshold > 0 && inputTokens > p.LongContextThreshold {
		return p.LongInput > 0 && p.LongOutput > 0
	}
	return p.Input > 0 && p.Output > 0
}

func modelInputCost(tokens, warm int, p config.Price) float64 {
	cached := min(max(0, warm), tokens)
	if p.LongContextThreshold > 0 && tokens > p.LongContextThreshold {
		return (float64(tokens-cached)*p.LongInput + float64(cached)*p.LongCachedInput) / 1e6
	}
	return (float64(tokens-cached)*p.Input + float64(cached)*p.CachedInput) / 1e6
}

func tokenCost(input, output int, p config.Price) float64 {
	if p.LongContextThreshold > 0 && input > p.LongContextThreshold {
		return (float64(input)*p.LongInput + float64(output)*p.LongOutput) / 1e6
	}
	return (float64(input)*p.Input + float64(output)*p.Output) / 1e6
}
