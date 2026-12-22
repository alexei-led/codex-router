package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/control"
	"github.com/alexei-led/codex-router/internal/registry"
	"github.com/alexei-led/codex-router/internal/route"
	"github.com/alexei-led/codex-router/internal/sessions"
)

type reportSummary struct {
	GeneratedAt           time.Time              `json:"generated_at"`
	Engine                route.EnginePreference `json:"engine,omitempty"`
	RoutingMode           string                 `json:"routing_mode,omitempty"`
	ClassifierMedian      time.Duration          `json:"classifier_median,omitempty"`
	Replies               int                    `json:"replies"`
	RecentRewrites        int                    `json:"recent_rewrites"`
	CompletedReplies      int                    `json:"completed_replies"`
	ProviderErrors        int                    `json:"provider_errors"`
	UpstreamErrors        int                    `json:"upstream_errors"`
	ClientCanceled        int                    `json:"client_canceled"`
	MissingCompletion     int                    `json:"missing_completion"`
	RouteChanges          int                    `json:"route_changes"`
	ModelSwitches         int                    `json:"model_switches"`
	ModelReturns          int                    `json:"model_returns"`
	EffortChanges         int                    `json:"effort_changes"`
	ContextFitHolds       int                    `json:"context_fit_holds"`
	CacheReusePercent     int                    `json:"session_cache_reuse_percent"`
	RoutedUSD             float64                `json:"routed_usd_estimate"`
	LastSentModel         string                 `json:"last_sent_model_alias,omitempty"`
	LastSentEffort        string                 `json:"last_sent_effort,omitempty"`
	LastServedModel       string                 `json:"last_served_model_alias,omitempty"`
	PriceCoverage         int                    `json:"routed_price_coverage"`
	BaselinePriceCoverage int                    `json:"baseline_price_coverage"`
	PairedPriceCoverage   int                    `json:"paired_price_coverage"`
	DecisionReasons       map[string]int         `json:"recent_decision_reasons"`
	Trace                 []reportTraceDecision  `json:"recent_comparison_trace,omitempty"`
}

type reportTraceDecision struct {
	Reason             string       `json:"reason"`
	Tier               string       `json:"tier,omitempty"`
	Activity           string       `json:"activity,omitempty"`
	Engine             string       `json:"engine,omitempty"`
	Requested          reportRoute  `json:"requested"`
	Selected           reportRoute  `json:"selected"`
	Table              *reportRoute `json:"table,omitempty"`
	Auto               *reportRoute `json:"auto,omitempty"`
	AutoHold           string       `json:"auto_hold,omitempty"`
	CacheLossTokens    int          `json:"cache_loss_tokens,omitempty"`
	MoveDeltaUSD       *float64     `json:"move_delta_usd,omitempty"`
	ReturnDeltaUSD     *float64     `json:"return_delta_usd,omitempty"`
	EstimateSource     string       `json:"estimate_source,omitempty"`
	ConsultantEligible bool         `json:"consultant_eligible,omitempty"`
	ConsultantReason   string       `json:"consultant_reason,omitempty"`
	ConsultantTotalUSD *float64     `json:"consultant_total_usd,omitempty"`
	SwitchIncrementUSD *float64     `json:"switch_increment_usd,omitempty"`
}

type reportRoute struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

func (c cli) report(args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	sessionQuery := fs.String("session", "", "session id, unique prefix, or label")
	outputPath := fs.String("output", "", "write the safe summary to a new file")
	includeTrace := fs.Bool("trace", false, "include a bounded comparison trace with model aliases")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() != 0 {
		return c.usageError(errors.New("report: unexpected argument"))
	}
	root, err := registry.Root(c.getenv)
	if err != nil {
		return c.fail(err)
	}
	listed, err := sessions.List("", root)
	if err != nil {
		return c.fail(err)
	}
	matches := listed
	if *sessionQuery != "" {
		matches = sessions.Resolve(listed, *sessionQuery)
	}
	if len(matches) == 0 {
		return c.fail(fmt.Errorf("report: no running session matches %q; see codex-router sessions", *sessionQuery))
	}
	if len(matches) > 1 {
		_, _ = fmt.Fprintln(c.stderr, "codex-router: report: select one session with --session")
		for _, match := range matches {
			_, _ = fmt.Fprintf(c.stderr, "  %s  %s\n", match.ID, match.Label)
		}
		return exitUsage
	}
	selected := matches[0]
	endpoints, _, err := registry.List(root)
	if err != nil {
		return c.fail(err)
	}
	i := slices.IndexFunc(endpoints, func(ep registry.Endpoint) bool { return ep.ID == selected.Endpoint })
	if i < 0 {
		return c.fail(errors.New("report: selected endpoint disappeared"))
	}
	client, err := control.Dial(endpoints[i].Socket)
	if err != nil {
		return c.fail(err)
	}
	defer func() { _ = client.Close() }()
	if client.Hello().EndpointID != selected.Endpoint {
		return c.fail(errors.New("report: session endpoint changed; try again"))
	}
	if err := client.Subscribe(selected.ID); err != nil {
		return c.fail(err)
	}
	select {
	case snap, ok := <-client.Snapshots():
		if !ok {
			return c.fail(control.ErrDisconnected)
		}
		summary := summarize(snap, time.Now(), *includeTrace)
		if *outputPath == "" {
			if err := writeReport(c.stdout, summary); err != nil {
				return c.fail(err)
			}
			return exitOK
		}
		file, err := os.OpenFile(*outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return c.fail(fmt.Errorf("report: create file: %w", err))
		}
		if err := writeReport(file, summary); err != nil {
			_ = file.Close()
			_ = os.Remove(*outputPath)
			return c.fail(err)
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(*outputPath)
			return c.fail(err)
		}
		_, _ = fmt.Fprintln(c.stdout, "wrote safe session summary")
		return exitOK
	case <-time.After(2 * time.Second):
		return c.fail(errors.New("report: timed out waiting for session snapshot"))
	}
}

func summarize(s route.Snapshot, now time.Time, includeTrace bool) reportSummary {
	aliases := reportModelAliases(s.Recent, s.Stats.LastSentModel, s.Stats.LastServedModel)
	out := reportSummary{
		GeneratedAt:           now.UTC(),
		RoutingMode:           string(s.RoutingMode),
		ClassifierMedian:      s.ClassifierMedian,
		Replies:               s.Stats.Replies,
		CompletedReplies:      s.Stats.CompletedReplies,
		ProviderErrors:        s.Stats.ProviderErrors,
		UpstreamErrors:        s.Stats.UpstreamErrors,
		ClientCanceled:        s.Stats.ClientCanceled,
		MissingCompletion:     s.Stats.MissingCompletion,
		RouteChanges:          s.Stats.Switches,
		ContextFitHolds:       s.Stats.FitHeld,
		CacheReusePercent:     s.Stats.CacheReusePct,
		RoutedUSD:             s.Stats.RoutedUSD,
		LastSentModel:         aliases[s.Stats.LastSentModel],
		LastSentEffort:        string(s.Stats.LastSentEffort),
		LastServedModel:       aliases[s.Stats.LastServedModel],
		PriceCoverage:         s.Stats.RoutedPricedReplies,
		BaselinePriceCoverage: s.Stats.BaselinePricedReplies,
		PairedPriceCoverage:   s.Stats.PricedReplies,
		DecisionReasons:       map[string]int{},
	}
	for _, d := range s.Recent {
		out.DecisionReasons[string(d.Reason)]++
		if d.Rewritten {
			out.RecentRewrites++
		}
	}
	if includeTrace {
		out.Trace = comparisonTrace(s.Recent, aliases)
	}
	out.Engine = s.EnginePreference
	out.ModelSwitches = s.Stats.ModelSwitches
	out.ModelReturns = s.Stats.ModelReturns
	out.EffortChanges = s.Stats.EffortChanges
	return out
}

func reportModelAliases(decisions []route.Decision, lastSent, lastServed string) map[string]string {
	aliases := map[string]string{}
	add := func(model string) {
		if model != "" {
			if _, ok := aliases[model]; !ok {
				aliases[model] = fmt.Sprintf("model_%d", len(aliases)+1)
			}
		}
	}
	for _, decision := range decisions {
		add(decision.Original.Model)
		add(decision.Route.Model)
		if decision.TableRoute != nil {
			add(decision.TableRoute.Model)
		}
		if decision.AutoRoute != nil {
			add(decision.AutoRoute.Model)
		}
	}
	add(lastSent)
	add(lastServed)
	return aliases
}

func comparisonTrace(decisions []route.Decision, aliases map[string]string) []reportTraceDecision {
	toRoute := func(candidate config.Route) reportRoute {
		return reportRoute{Model: aliases[candidate.Model], Effort: string(candidate.Effort)}
	}
	trace := make([]reportTraceDecision, 0, len(decisions))
	for _, d := range decisions {
		entry := reportTraceDecision{
			Reason: string(d.Reason), Tier: string(d.Tier), Activity: string(d.EffectiveActivity), Engine: string(d.Engine),
			Requested: toRoute(d.Original), Selected: toRoute(d.Route), AutoHold: d.AutoHold,
			CacheLossTokens: d.AutoCacheLossTokens, MoveDeltaUSD: d.AutoMoveUSD,
			ReturnDeltaUSD: d.AutoReturnUSD, EstimateSource: d.AutoEstimateSource,
			ConsultantEligible: d.ConsultantEligible, ConsultantReason: d.ConsultantReason,
			ConsultantTotalUSD: d.ConsultantTotalUSD, SwitchIncrementUSD: d.ConsultantSwitchIncrementUSD,
		}
		if d.TableRoute != nil {
			r := toRoute(*d.TableRoute)
			entry.Table = &r
		}
		if d.AutoRoute != nil {
			r := toRoute(*d.AutoRoute)
			entry.Auto = &r
		}
		trace = append(trace, entry)
	}
	return trace
}

func writeReport(w io.Writer, summary reportSummary) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		return fmt.Errorf("report: encode: %w", err)
	}
	return nil
}
