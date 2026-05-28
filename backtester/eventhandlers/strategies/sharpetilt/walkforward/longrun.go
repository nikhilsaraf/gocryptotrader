// longrun runs the production R1 config against three buy-side benchmarks
// (100% BTC, equal-weight basket never-rebalance, equal-weight basket monthly)
// over a multi-year window using cached 1m closes. Output is full-window,
// quarterly, and monthly tables of return/Sharpe/Sortino/MaxDD.
package main

import (
	"fmt"
	"os"
	"time"
)

// longrunPairs is the 21-asset universe used by the longrun mode (drops ARB,
// OP, ICP, AR which were not yet listed on Binance at 2021-01-01).
var longrunPairs = []string{
	"BTC", "ETH", "DOGE", "XRP", "SOL", "ZEC", "LINK", "AVAX", "USDC", "HBAR",
	"XLM", "FIL", "LTC", "BAT", "MANA", "ZRX", "KSM", "ALGO", "NEAR", "XTZ", "TRX",
}

// longrunFetchChunks splits the 2021-01-01..2026-01-01 cache extension into
// yearly pre-window slices and two post-window slices sized to the existing
// per-pair cache tails (Group A ends 2025-06-30; Group B ends 2025-03-31).
var longrunFetchChunks = []struct{ cfg, start, end string }{
	{"/tmp/api21_2021.strat", "2021-01-01", "2022-01-01"},
	{"/tmp/api21_2022.strat", "2022-01-01", "2023-01-01"},
	{"/tmp/api21_2023.strat", "2023-01-01", "2024-01-01"},
	{"/tmp/api21_2024.strat", "2024-01-01", "2024-10-01"},
	{"/tmp/api10_postA.strat", "2025-07-01", "2026-01-01"},
	{"/tmp/api11_postB.strat", "2025-04-01", "2026-01-01"},
}

type periodWindow struct {
	name string
	s, e time.Time
}

type labeledCurve struct {
	name  string
	curve []point
}

func runLongRun(full map[string][]point) {
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	winStart, winEnd := d("2021-01-01"), d("2026-01-01")
	buildMatrix(full, winStart, winEnd)
	computeBTCRegime(1440)
	scoreS, scoreE = winStart, winEnd

	t0 := time.Now()
	r1Curve := simulateCombo(defaultTestBands(), true, 4, 1440, true)
	btcCurve := buyHold("BTC")
	ewNever := equalWeightCurve(0)
	ewMonthly := equalWeightCurve(30 * 1440) // 30 days * 1440 min/day
	elapsed := time.Since(t0)

	series := []labeledCurve{
		{"R1 (21-asset reversion ensemble)", r1Curve},
		{"100% BTC buy-and-hold", btcCurve},
		{"EW-20 (never rebalance)", ewNever},
		{"EW-20 (monthly rebalance)", ewMonthly},
	}

	quarters := makeQuarters(winStart, winEnd)
	months := makeMonths(winStart, winEnd)
	out := buildLongRunOutput(series, quarters, months, elapsed)

	outPath := dir + "/walkforward/longrun_results.md"
	if err := os.WriteFile(outPath, []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("LONGRUN_DONE")
}

// buyHold builds a buy-and-hold equity curve for the named asset starting
// with $10k at t=0.
func buyHold(name string) []point {
	px := seriesOf(name)
	out := make([]point, len(px))
	if len(px) == 0 || px[0].v <= 0 {
		return out
	}
	qty := 10000.0 / px[0].v
	for t := range px {
		out[t] = point{t: px[t].t, v: qty * px[t].v}
	}
	return out
}

// equalWeightCurve builds an equal-weight basket curve over all non-USDC pairs
// in the current universe; rebalanceEvery=0 disables periodic rebalancing.
// Round-trip trade cost is applied to the gross dollar amount rebalanced.
func equalWeightCurve(rebalanceEvery int) []point {
	na, n := len(pairs), len(times)
	var uni []int
	for i, p := range pairs {
		if p == "USDC" { // USDC is a stablecoin in the universe — exclude from basket
			continue
		}
		uni = append(uni, i)
	}
	nu := float64(len(uni))
	qty := make([]float64, na)
	for _, a := range uni {
		if prices[a][0] > 0 {
			qty[a] = (10000.0 / nu) / prices[a][0]
		}
	}
	out := make([]point, n)
	for t := 0; t < n; t++ {
		if rebalanceEvery > 0 && t > 0 && t%rebalanceEvery == 0 {
			var total float64
			for _, a := range uni {
				total += qty[a] * prices[a][t]
			}
			if total > 0 {
				target := total / nu
				var gross float64
				for _, a := range uni {
					cur := qty[a] * prices[a][t]
					if cur > target {
						gross += cur - target
					}
				}
				newTotal := total - gross*2*tradeCost
				newTarget := newTotal / nu
				for _, a := range uni {
					if prices[a][t] > 0 {
						qty[a] = newTarget / prices[a][t]
					}
				}
			}
		}
		var v float64
		for _, a := range uni {
			v += qty[a] * prices[a][t]
		}
		out[t] = point{t: times[t], v: v}
	}
	return out
}

// computeMaxDD returns the maximum peak-to-trough drawdown as a positive
// fraction (e.g. 0.42 = -42% trough from prior peak).
func computeMaxDD(curve []point) float64 {
	if len(curve) == 0 {
		return 0
	}
	peak := curve[0].v
	var maxDD float64
	for _, p := range curve {
		if p.v > peak {
			peak = p.v
		}
		if peak > 0 {
			dd := (peak - p.v) / peak
			if dd > maxDD {
				maxDD = dd
			}
		}
	}
	return maxDD
}

// makeQuarters returns aligned calendar-quarter windows that overlap [s,e).
func makeQuarters(s, e time.Time) []periodWindow {
	var out []periodWindow
	qIdx := (int(s.Month()) - 1) / 3
	qStart := time.Date(s.Year(), time.Month(qIdx*3+1), 1, 0, 0, 0, 0, time.UTC)
	for qStart.Before(e) {
		q := (int(qStart.Month())-1)/3 + 1
		qEnd := qStart.AddDate(0, 3, 0).Add(-time.Minute)
		out = append(out, periodWindow{name: fmt.Sprintf("%dQ%d", qStart.Year(), q), s: qStart, e: qEnd})
		qStart = qStart.AddDate(0, 3, 0)
	}
	return out
}

// makeMonths returns aligned calendar-month windows that overlap [s,e).
func makeMonths(s, e time.Time) []periodWindow {
	var out []periodWindow
	mStart := time.Date(s.Year(), s.Month(), 1, 0, 0, 0, 0, time.UTC)
	for mStart.Before(e) {
		mEnd := mStart.AddDate(0, 1, 0).Add(-time.Minute)
		out = append(out, periodWindow{name: mStart.Format("2006-01"), s: mStart, e: mEnd})
		mStart = mStart.AddDate(0, 1, 0)
	}
	return out
}

// buildLongRunOutput renders the §1 full-window, §2 quarterly, §3 monthly
// markdown tables for the supplied series + period windows.
func buildLongRunOutput(series []labeledCurve, quarters, months []periodWindow, elapsed time.Duration) string {
	out := "# sharpetilt longrun — R1 vs benchmarks, 2021-01-01..2025-12-31 (1m bars)\n\n"
	out += fmt.Sprintf("Runtime: **%s**. Universe: 21 assets (drops ARB/OP/ICP/AR for window-start availability). USDT cash.\n", elapsed.Round(time.Millisecond))
	out += "Trade cost: 0.075%/side (= 0.15% round-trip). EW basket excludes USDC. $10k start.\n\n"

	out += "## §1 Full-window\n\n| Strategy | Return | Sharpe | Sortino | MaxDD |\n|---|---|---|---|---|\n"
	for _, s := range series {
		ret := windowReturn(s.curve, scoreS, scoreE)
		sh := windowSharpe(s.curve, scoreS, scoreE)
		so := windowSortino(s.curve, scoreS, scoreE)
		dd := computeMaxDD(s.curve)
		out += fmt.Sprintf("| %s | %+.2f%% | %.2f | %.2f | -%.1f%% |\n", s.name, ret*100, sh, so, dd*100)
	}

	out += "\n## §2 Quarterly\n\nReturn / Sharpe per quarter.\n\n| Quarter |"
	for _, s := range series {
		out += " " + s.name + " |"
	}
	out += "\n|---|" + repeat("---|", len(series)) + "\n"
	for _, q := range quarters {
		out += "| " + q.name + " |"
		for _, s := range series {
			ret := windowReturn(s.curve, q.s, q.e)
			sh := windowSharpe(s.curve, q.s, q.e)
			out += fmt.Sprintf(" %+.1f%% / %.2f |", ret*100, sh)
		}
		out += "\n"
	}

	out += "\n## §3 Monthly\n\nReturn per month.\n\n| Month |"
	for _, s := range series {
		out += " " + s.name + " |"
	}
	out += "\n|---|" + repeat("---|", len(series)) + "\n"
	for _, m := range months {
		out += "| " + m.name + " |"
		for _, s := range series {
			ret := windowReturn(s.curve, m.s, m.e)
			out += fmt.Sprintf(" %+.1f%% |", ret*100)
		}
		out += "\n"
	}
	return out
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}
