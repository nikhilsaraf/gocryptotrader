// Command walkforward optimizes each sub-signal (Sharpe, Sortino, RSI, SMA, EMA)
// independently over a one-month scoring window using cached 1m candles. Each
// indicator is a memoized per-(period[,direction]) signal provider; a shared
// allocation engine turns a signal into target weights via a z-gate vs the
// portfolio signal, an optional cash gate, an edge>N*cost rebalance gate and a
// drift band. Within each indicator cohort every (period,z,exclude,edge,cash)
// combination is evaluated and ranked by the equity Sharpe, and the cohort
// winner is the seed for the later combination stage.
//
// Usage: walkforward           run the full staged optimization
//
//	walkforward smoke     run a few configs as a correctness check
package main

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/config"
	btkline "github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	backtest "github.com/thrasher-corp/gocryptotrader/backtester/engine"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/drivers"
	sqlite3 "github.com/thrasher-corp/gocryptotrader/database/drivers/sqlite3"
	"github.com/thrasher-corp/gocryptotrader/database/repository"
	dbcandle "github.com/thrasher-corp/gocryptotrader/database/repository/candle"
	dbexchange "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	gctlog "github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/goose"
)

const (
	dir          = "/tmp/backtest-gocryptotrader/rsi-worktree/backtester/eventhandlers/strategies/sharpetilt"
	apiTemplate  = "/tmp/api10.strat"
	migrationDir = "/tmp/backtest-gocryptotrader/rsi-worktree/database/migrations"
	dbDir        = "/tmp"
	dbFile       = "sharpetilt_cache.db"
	exchangeName = "binance"
	resultsPath  = dir + "/walkforward/combine_stage_results.md"
	dbIntervalS  = int64(60)
	driftBand    = 0.005
	tradeCost    = 0.00075 // per side; round-trip = 2x
)

// full original tradeable universe (BTC first for regime/initBTC; USDT is cash,
// REP excluded for lack of data). The meta mode uses all of these.
var pairs = []string{
	"BTC", "ETH", "DOGE", "XRP", "SOL", "ZEC", "LINK", "AVAX", "USDC", "HBAR",
	"XLM", "FIL", "LTC", "ARB", "OP", "ICP", "BAT", "MANA", "ZRX", "KSM",
	"ALGO", "AR", "NEAR", "XTZ", "TRX",
}

// data range + fetch config (mutable: OOS mode points these at Q1 2025).
var (
	dataStart = "2025-04-01"
	dataEnd   = "2025-07-01"
	apiCfg    = apiTemplate
)

// search dimensions (sub-hour bands removed: periods >= 60m)
var (
	periodOpts = []float64{60, 180, 1440, 4320} // 1h, 3h, 1d, 3d (in 1m bars)
	zOpts      = []float64{0.5, 1.0, 1.5, 2.0, 2.5}
	excOpts    = []bool{false, true}
	edgeOpts   = []float64{1, 2, 4, 8} // rebalance only if buy edge > N * round-trip cost
	cashOpts   = []bool{false, true}   // invest only if the average signal is positive
)

// indicators is the set of sub-signals optimized independently this stage.
var indicators = []struct {
	kind string
	dirs []int // +1 momentum, -1 reversion; one entry for single-direction signals
}{
	{"sharpe", []int{+1}},
	{"sortino", []int{+1}},
	{"rsi", []int{+1, -1}},
	{"sma", []int{+1}},
	{"ema", []int{+1}},
}

type point struct {
	t time.Time
	v float64
}

type params struct {
	period   float64
	zlim     float64
	excNeg   bool
	edgeMult float64
	cashGate bool
}

type result struct {
	indicator string
	desc      string
	sharpe    float64
	sortino   float64
	ret       float64
}

var (
	times    []time.Time
	prices   [][]float64 // [asset][t]
	btcAbove []bool      // BTC above its trend SMA at bar t (regime gate)
	scoreS   time.Time
	scoreE   time.Time
)

// computeBTCRegime marks bars where BTC is above its SMA(period) — the
// market-regime cash gate (#5).
func computeBTCRegime(period int) {
	idx := 0
	for i, p := range pairs {
		if p == "BTC" {
			idx = i
		}
	}
	px := prices[idx]
	btcAbove = make([]bool, len(px))
	var sum float64
	var win []float64
	for t := range px {
		sum += px[t]
		win = append(win, px[t])
		if len(win) > period {
			sum -= win[0]
			win = win[1:]
		}
		if len(win) >= period {
			btcAbove[t] = px[t] > sum/float64(period)
		}
	}
}

func main() {
	setupLogger()
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	arg := ""
	if len(os.Args) > 1 {
		arg = os.Args[1]
	}
	// OOS mode evaluates the same search on a disjoint window. The optional
	// second arg selects the window: "q1" = Q1 2025, "q4" = Q4 2024.
	oos := arg == "oos"
	oosLabel := "q1"
	scoreStart, scoreEnd := "2025-04-01", "2025-06-30"
	if arg == "universe" || arg == "meta" || arg == "meta2" {
		// these span Q4-2024 + Q1-2025 (both cached).
		dataStart, dataEnd = "2024-10-01", "2025-07-01"
	}
	if arg == "fetch" {
		// fetch the extra universe tokens for Q4-2024 + Q1-2025 (or with an
		// explicit cfg path arg, fetch whatever that cfg specifies).
		if len(os.Args) >= 3 {
			apiCfg = os.Args[2]
			if cfg, cerr := config.ReadStrategyConfigFromFile(apiCfg); cerr == nil {
				// Date-only form for the skip-check key (dates are midnight UTC by convention).
				dataStart = cfg.DataSettings.APIData.StartDate.UTC().Format("2006-01-02")
				dataEnd = cfg.DataSettings.APIData.EndDate.UTC().Format("2006-01-02")
			}
		} else {
			dataStart, dataEnd = "2024-10-01", "2025-04-01"
			apiCfg = "/tmp/api15_new.strat"
		}
	}
	if oos {
		if len(os.Args) > 2 {
			oosLabel = os.Args[2]
		}
		switch oosLabel {
		case "q4":
			dataStart, dataEnd = "2024-10-01", "2025-01-01"
			apiCfg = "/tmp/api10_q4.strat"
			scoreStart, scoreEnd = "2024-10-01", "2024-12-31"
		default:
			oosLabel = "q1"
			dataStart, dataEnd = "2025-01-01", "2025-04-01"
			apiCfg = "/tmp/api10_q1.strat"
			scoreStart, scoreEnd = "2025-01-01", "2025-03-31"
		}
	}

	if err := setupDB(); err != nil {
		fmt.Println("setupDB:", err)
		os.Exit(1)
	}
	if arg == "fetch" {
		if err := fetchConfig(); err != nil {
			fmt.Println("fetch:", err)
			os.Exit(1)
		}
		fmt.Println("FETCH_DONE")
		return
	}
	if arg == "longrun" {
		// 21-asset universe (drop ARB/OP/ICP/AR — unavailable on Binance at 2021-01-01).
		pairs = longrunPairs
		// Direct Binance fetch with bounded concurrency — the engine path
		// pacing-throttles 1m fetches too aggressively for a 5-year window.
		fetchStart, _ := time.Parse("2006-01-02", "2021-01-01")
		fetchEnd, _ := time.Parse("2006-01-02", "2026-01-01")
		fmt.Fprintf(os.Stderr, "directFetch over %s..%s, %d pairs, concurrency %d\n",
			fetchStart.Format("2006-01-02"), fetchEnd.Format("2006-01-02"), len(longrunPairs), fetchConcurrency)
		if ferr := directFetchAll(longrunPairs, fetchStart, fetchEnd); ferr != nil {
			fmt.Println("directFetch:", ferr)
			os.Exit(1)
		}
		dataStart, dataEnd = "2021-01-01", "2026-01-01"
		full, lerr := loadCloses()
		if lerr != nil {
			fmt.Println("loadCloses:", lerr)
			os.Exit(1)
		}
		runLongRun(full)
		return
	}
	if err := ensureData(); err != nil {
		fmt.Println("ensureData:", err)
		os.Exit(1)
	}
	full, err := loadCloses()
	if err != nil {
		fmt.Println("loadCloses:", err)
		os.Exit(1)
	}
	if arg == "universe" {
		runUniverseMode(full)
		return
	}
	if arg == "meta" {
		runMetaMode(full)
		return
	}
	if arg == "meta2" {
		runMeta2(full)
		return
	}

	simS, simE := d(scoreStart), d(scoreEnd)
	scoreS, scoreE = simS, simE
	buildMatrix(full, simS, simE)

	if arg == "smoke" {
		runSmoke()
		return
	}
	computeBTCRegime(1440) // 1-day BTC trend for the regime cash gate
	t0 := time.Now()
	var mu sync.Mutex
	var all []result
	combos := 0
	record := func(desc string, curve []point) {
		r := result{desc: desc, sharpe: windowSharpe(curve, scoreS, scoreE), sortino: windowSortino(curve, scoreS, scoreE), ret: windowReturn(curve, scoreS, scoreE)}
		mu.Lock()
		all = append(all, r)
		combos++
		mu.Unlock()
	}

	type stype struct {
		kind string
		sgn  int
	}
	stypes := []stype{
		{"sharpe", +1}, {"sortino", +1},
		{"rsi", +1}, {"rsi", -1},
		{"sma", +1}, {"sma", -1},
		{"ema", +1}, {"ema", -1},
	}
	combPeriods := []float64{1440, 4320}
	minHoldOpts := []int{0, 1440} // no-hold vs 1-day min hold between trades (#6)
	regimeOpts := []bool{false, true}

	// Stage 2a: optimize each signal type's atom within its cohort (parallel
	// across types) and advance the best-Sharpe atom.
	type atom struct {
		st     stype
		period float64
		zlim   float64
		excNeg bool
		sig    [][]float64
		desc   string
	}
	winners := make([]atom, len(stypes))
	var wg sync.WaitGroup
	for ti := range stypes {
		wg.Add(1)
		go func(ti int) {
			defer wg.Done()
			st := stypes[ti]
			best := atom{}
			bestSh := math.Inf(-1)
			for _, p := range combPeriods {
				sig := computeSignal(st.kind, int(p), st.sgn)
				for _, z := range zOpts {
					for _, ex := range excOpts {
						for _, eg := range edgeOpts {
							for _, cg := range cashOpts {
								curve := simulateSignal(sig, params{p, z, ex, eg, cg})
								record("[1band] "+descParams(st.kind, st.sgn, params{p, z, ex, eg, cg}), curve)
								if sh := windowSharpe(curve, scoreS, scoreE); sh > bestSh {
									bestSh = sh
									best = atom{st, p, z, ex, sig, fmt.Sprintf("%s%s/%gm/z%.1f", st.kind, dirTag(st.kind, st.sgn), p, z)}
								}
							}
						}
					}
				}
			}
			winners[ti] = best
		}(ti)
	}
	wg.Wait()

	// Stage 2b: combine the cohort winners (2 and 3 bands) over allocation
	// profile x cash gate x edge x min-hold x BTC-regime gate, in parallel.
	type job struct {
		idx []int
		w   []float64
		cg  bool
		eg  float64
		mh  int
		rg  bool
	}
	var jobs []job
	n := len(winners)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			for _, w := range allocProfilesFor(2) {
				for _, cg := range cashOpts {
					for _, eg := range edgeOpts {
						for _, mh := range minHoldOpts {
							for _, rg := range regimeOpts {
								jobs = append(jobs, job{[]int{i, j}, w, cg, eg, mh, rg})
							}
						}
					}
				}
			}
			for k := j + 1; k < n; k++ {
				for _, w := range allocProfilesFor(3) {
					for _, cg := range cashOpts {
						for _, eg := range edgeOpts {
							for _, mh := range minHoldOpts {
								for _, rg := range regimeOpts {
									jobs = append(jobs, job{[]int{i, j, k}, w, cg, eg, mh, rg})
								}
							}
						}
					}
				}
			}
		}
	}
	runJob := func(jb job) {
		bands := make([]sigBand, len(jb.idx))
		labels := ""
		for m, i := range jb.idx {
			w := winners[i]
			bands[m] = sigBand{sig: w.sig, zlim: w.zlim, excNeg: w.excNeg, alloc: jb.w[m], period: w.period}
			if m > 0 {
				labels += " + "
			}
			labels += fmt.Sprintf("%s@%.0f%%", w.desc, jb.w[m]*100)
		}
		tags := fmt.Sprintf(" edge%gx", jb.eg)
		if jb.cg {
			tags += "/cash"
		}
		if jb.mh > 0 {
			tags += "/hold1d"
		}
		if jb.rg {
			tags += "/btcRegime"
		}
		curve := simulateCombo(bands, jb.cg, jb.eg, jb.mh, jb.rg)
		record(fmt.Sprintf("[%dband] %s%s", len(jb.idx), labels, tags), curve)
	}
	jobCh := make(chan job, 256)
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for jb := range jobCh {
				runJob(jb)
			}
		}()
	}
	for _, jb := range jobs {
		jobCh <- jb
	}
	close(jobCh)
	wg.Wait()
	elapsed := time.Since(t0)

	btc := windowReturn(seriesOf("BTC"), scoreS, scoreE) - 2*tradeCost
	ew := equalWeightReturn(scoreS, scoreE) - 2*tradeCost
	sort.Slice(all, func(i, j int) bool { return all[i].sharpe > all[j].sharpe })

	outPath := resultsPath
	title := "combine stage — in-sample 2025-04-01..06-30"
	if oos {
		outPath = fmt.Sprintf("%s/walkforward/oos_results_%s.md", dir, oosLabel)
		title = fmt.Sprintf("OUT-OF-SAMPLE validation — %s (%s..%s), disjoint from the in-sample window", oosLabel, scoreStart, scoreEnd)
	}
	out := "# sharpetilt " + title + " (1m)\n\n"
	out += fmt.Sprintf("Combinations evaluated: **%d** · runtime **%s** · cores %d.\n", combos, elapsed.Round(time.Millisecond), runtime.NumCPU())
	out += fmt.Sprintf("Benchmarks: BTC %+.2f%%, equal-weight %+.2f%%. Ranked by equity Sharpe (Sortino shown too).\n\n", btc*100, ew*100)
	out += "## Top 25\n\n| # | Sharpe | Sortino | Return | Config |\n|---|---|---|---|---|\n"
	for i := 0; i < 25 && i < len(all); i++ {
		out += fmt.Sprintf("| %d | %.2f | %.2f | %+.2f%% | %s |\n", i+1, all[i].sharpe, all[i].sortino, all[i].ret*100, all[i].desc)
	}

	if err := os.WriteFile(outPath, []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("STAGE_DONE")
}

func dirTag(kind string, sgn int) string {
	if kind == "rsi" || kind == "sma" || kind == "ema" {
		if sgn > 0 {
			return "/mom"
		}
		return "/rev"
	}
	return ""
}

func allocProfilesFor(k int) [][]float64 {
	switch k {
	case 2:
		return [][]float64{{0.5, 0.5}, {0.7, 0.3}, {0.3, 0.7}, {0.6, 0.4}, {0.4, 0.6}}
	case 3:
		return [][]float64{{0.34, 0.33, 0.33}, {0.5, 0.25, 0.25}, {0.25, 0.5, 0.25}, {0.25, 0.25, 0.5}, {0.4, 0.4, 0.2}, {0.2, 0.4, 0.4}}
	}
	return [][]float64{{1}}
}

func runSmoke() {
	fmt.Println("SMOKE — a few configs to verify correctness (not the full test)")
	cases := []struct {
		kind string
		sgn  int
		p    params
	}{
		{"sharpe", +1, params{1440, 1.0, true, 4, true}},
		{"sortino", +1, params{1440, 1.0, false, 4, false}},
		{"rsi", -1, params{1440, 1.0, false, 2, false}},
		{"sma", +1, params{1440, 1.0, false, 4, true}},
		{"ema", +1, params{180, 1.5, false, 1, false}},
	}
	for _, c := range cases {
		sig := computeSignal(c.kind, int(c.p.period), c.sgn)
		curve := simulateSignal(sig, c.p)
		fmt.Printf("%-30s final=$%.0f ret=%+.2f%% sharpe=%.2f pts=%d\n",
			descParams(c.kind, c.sgn, c.p), curve[len(curve)-1].v,
			windowReturn(curve, scoreS, scoreE)*100, windowSharpe(curve, scoreS, scoreE), len(curve))
	}
}

func descParams(kind string, sgn int, p params) string {
	dirStr := ""
	if kind == "rsi" {
		if sgn > 0 {
			dirStr = "/mom"
		} else {
			dirStr = "/rev"
		}
	}
	ex := ""
	if p.excNeg {
		ex = "/exΘ"
	}
	cg := ""
	if p.cashGate {
		cg = "/cash"
	}
	return fmt.Sprintf("%s%s p=%gm z%.1f edge%gx%s%s", kind, dirStr, p.period, p.zlim, p.edgeMult, ex, cg)
}

// computeSignal returns a per-asset, per-bar signal series (NaN until warm).
// Every signal is centred so that >0 means bullish/strong, enabling a uniform
// allocation engine and cash gate. sgn flips RSI between momentum/reversion.
func computeSignal(kind string, period, sgn int) [][]float64 {
	na, n := len(pairs), len(times)
	out := mat(na, n)
	for a := 0; a < na; a++ {
		px := prices[a]
		switch kind {
		case "sharpe", "sortino":
			// m = EWMA mean return; v = EWMA variance (sharpe) or EWMA
			// downside-squared (sortino). signal = m / sqrt(v).
			alpha := 2.0 / (float64(period) + 1.0)
			var m, v float64
			bars := 0
			for t := 0; t < n; t++ {
				out[a][t] = math.NaN()
				if t > 0 && px[t-1] > 0 && px[t] > 0 {
					r := px[t]/px[t-1] - 1
					pm := m
					if kind == "sortino" {
						dn := 0.0
						if r < 0 {
							dn = r
						}
						v = (1 - alpha) * (v + alpha*dn*dn)
					} else {
						v = (1 - alpha) * (v + alpha*(r-pm)*(r-pm))
					}
					m = pm + alpha*(r-pm)
					bars++
				}
				if bars >= period {
					if sd := math.Sqrt(v); sd > 0 {
						out[a][t] = m / sd
					}
				}
			}
		case "ema":
			alpha := 2.0 / (float64(period) + 1.0)
			ema := px[0]
			for t := 0; t < n; t++ {
				out[a][t] = math.NaN()
				if px[t] > 0 {
					ema = ema + alpha*(px[t]-ema)
				}
				if t >= period && ema > 0 {
					out[a][t] = float64(sgn) * (px[t]/ema - 1)
				}
			}
		case "sma":
			var sum float64
			for t := 0; t < n; t++ {
				out[a][t] = math.NaN()
				sum += px[t]
				if t >= period {
					sum -= px[t-period]
				}
				if t >= period-1 {
					sma := sum / float64(period)
					if sma > 0 {
						out[a][t] = float64(sgn) * (px[t]/sma - 1)
					}
				}
			}
		case "rsi":
			alpha := 1.0 / float64(period) // Wilder smoothing
			var avgGain, avgLoss float64
			for t := 0; t < n; t++ {
				out[a][t] = math.NaN()
				if t > 0 {
					ch := px[t] - px[t-1]
					g, l := 0.0, 0.0
					if ch > 0 {
						g = ch
					} else {
						l = -ch
					}
					avgGain += alpha * (g - avgGain)
					avgLoss += alpha * (l - avgLoss)
				}
				if t >= period {
					rsi := 100.0
					if avgLoss > 0 {
						rsi = 100 - 100/(1+avgGain/avgLoss)
					}
					out[a][t] = float64(sgn) * (rsi - 50) // momentum: high RSI bullish; rev flips
				}
			}
		}
	}
	return out
}

// simulateSignal turns a signal series into an equity curve. Target weights come
// from a z-gate of each asset's signal vs the dollar-weighted portfolio signal;
// an optional cash gate forces cash when the average signal is non-positive; a
// drift band plus an edge>N*roundTripCost gate (buys only — de-risking is never
// gated) control turnover. Targets are EWMA-smoothed by the period's decay.
func simulateSignal(sig [][]float64, p params) []point {
	na, n := len(pairs), len(times)
	alpha := 2.0 / (p.period + 1.0)
	roundTrip := 2 * tradeCost
	meanGap := make([]float64, na)
	varGap := make([]float64, na)
	prevTarget := make([]float64, na)
	qty := make([]float64, na)
	cash := 10000.0
	eq := make([]point, 0, n)

	for t := 0; t < n; t++ {
		total := cash
		for a := range pairs {
			total += qty[a] * prices[a][t]
		}
		// average and dollar-weighted portfolio signal over valid assets
		var meanSig, wSig float64
		var nv int
		for a := range pairs {
			s := sig[a][t]
			if math.IsNaN(s) {
				continue
			}
			meanSig += s
			nv++
			if total > 0 {
				wSig += (qty[a] * prices[a][t] / total) * s
			}
		}
		if nv > 0 {
			meanSig /= float64(nv)
		}

		raw := make([]float64, na)
		zc := make([]float64, na)
		forceCash := p.cashGate && (nv == 0 || meanSig <= 0)
		if !forceCash {
			scores := make([]float64, na)
			var sum float64
			for a := range pairs {
				s := sig[a][t]
				if math.IsNaN(s) {
					continue
				}
				gap := s - wSig
				mg := meanGap[a]
				varGap[a] = (1 - alpha) * (varGap[a] + alpha*(gap-mg)*(gap-mg))
				meanGap[a] = mg + alpha*(gap-mg)
				if sd := math.Sqrt(varGap[a]); sd > 0 {
					z := gap / sd
					zc[a] = z
					if p.excNeg && s < 0 {
						continue
					}
					if z > p.zlim {
						scores[a] = z - p.zlim
						sum += scores[a]
					}
				}
			}
			if sum > 0 {
				for a := range pairs {
					raw[a] = scores[a] / sum
				}
			}
		}
		// EWMA-smooth targets
		targets := make([]float64, na)
		for a := range pairs {
			targets[a] = prevTarget[a] + alpha*(raw[a]-prevTarget[a])
			prevTarget[a] = targets[a]
		}
		if total > 0 {
			for a := range pairs { // sells / de-risk first (never edge-gated)
				if prices[a][t] <= 0 {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				if cur-targets[a] <= driftBand {
					continue
				}
				dv := targets[a]*total - qty[a]*prices[a][t] // < 0
				qty[a] += dv / prices[a][t]
				cash += (-dv) * (1 - tradeCost)
			}
			for a := range pairs { // buys / increase (edge-gated)
				if prices[a][t] <= 0 {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				dw := targets[a] - cur
				if dw <= driftBand {
					continue
				}
				conviction := zc[a]
				if conviction < 0 {
					conviction = 0
				}
				if dw*conviction <= p.edgeMult*roundTrip {
					continue
				}
				dv := dw * total
				if dv > cash {
					dv = cash
				}
				qty[a] += dv / prices[a][t]
				cash -= dv * (1 + tradeCost)
			}
		}
		v := cash
		for a := range pairs {
			v += qty[a] * prices[a][t]
		}
		eq = append(eq, point{t: times[t], v: v})
	}
	return eq
}

// sigBand is one signal in a combined ensemble: a precomputed signal series,
// its z-limit and excludeNeg, its budget share, the period (for decay), and an
// optional regime activation (activeWhen: 0=always, +1=only when BTC is in an
// up-regime, -1=only in a down-regime) used by the regime-switched meta-strategy.
type sigBand struct {
	sig        [][]float64
	zlim       float64
	excNeg     bool
	alloc      float64
	period     float64
	activeWhen int
}

// simulateCombo runs an ensemble of signal bands. Each band z-gates its own
// signal vs the dollar-weighted portfolio of that signal and distributes its
// alloc budget across qualifiers; budgets sum to <=1 (remainder = cash). When
// cashGate is on, a band deploys only if its average signal is positive. The
// edge>N*roundTripCost gate applies to buys only (de-risking never gated).
func simulateCombo(bands []sigBand, cashGate bool, edgeMult float64, minHold int, regime bool) []point {
	na, n := len(pairs), len(times)
	nb := len(bands)
	roundTrip := 2 * tradeCost
	alpha := make([]float64, nb)
	maxPeriod := 0.0
	for b := range bands {
		alpha[b] = 2.0 / (bands[b].period + 1.0)
		if bands[b].period > maxPeriod {
			maxPeriod = bands[b].period
		}
	}
	smooth := 2.0 / (maxPeriod + 1.0)
	meanGap := mat(nb, na)
	varGap := mat(nb, na)
	prevTarget := make([]float64, na)
	qty := make([]float64, na)
	lastTrade := make([]int, na)
	for a := range lastTrade {
		lastTrade[a] = -minHold
	}
	cash := 10000.0
	eq := make([]point, 0, n)

	for t := 0; t < n; t++ {
		total := cash
		for a := range pairs {
			total += qty[a] * prices[a][t]
		}
		raw := make([]float64, na)
		conv := make([]float64, na) // blended conviction for the edge gate
		regimeCash := regime && t < len(btcAbove) && !btcAbove[t]
		reg := -1
		if t < len(btcAbove) && btcAbove[t] {
			reg = 1
		}
		for b := range bands {
			if regimeCash {
				break // BTC below its trend MA: force de-risk to cash this bar
			}
			if bands[b].activeWhen != 0 && bands[b].activeWhen != reg {
				continue // band inactive in the current regime (meta-strategy switch)
			}
			var meanSig, wSig float64
			var nv int
			for a := range pairs {
				s := bands[b].sig[a][t]
				if math.IsNaN(s) {
					continue
				}
				meanSig += s
				nv++
				if total > 0 {
					wSig += (qty[a] * prices[a][t] / total) * s
				}
			}
			if nv > 0 {
				meanSig /= float64(nv)
			}
			if cashGate && (nv == 0 || meanSig <= 0) {
				continue // this band's budget stays in cash
			}
			scores := make([]float64, na)
			var sum float64
			for a := range pairs {
				s := bands[b].sig[a][t]
				if math.IsNaN(s) {
					continue
				}
				gap := s - wSig
				mg := meanGap[b][a]
				varGap[b][a] = (1 - alpha[b]) * (varGap[b][a] + alpha[b]*(gap-mg)*(gap-mg))
				meanGap[b][a] = mg + alpha[b]*(gap-mg)
				if sd := math.Sqrt(varGap[b][a]); sd > 0 {
					z := gap / sd
					if bands[b].excNeg && s < 0 {
						continue
					}
					if z > bands[b].zlim {
						scores[a] = z - bands[b].zlim
						sum += scores[a]
					}
				}
			}
			if sum > 0 {
				for a := range pairs {
					contrib := bands[b].alloc * scores[a] / sum
					raw[a] += contrib
					conv[a] += bands[b].alloc * (scores[a]) // conviction weighted by alloc
				}
			}
		}
		targets := make([]float64, na)
		for a := range pairs {
			targets[a] = prevTarget[a] + smooth*(raw[a]-prevTarget[a])
			prevTarget[a] = targets[a]
		}
		if total > 0 {
			for a := range pairs { // de-risk first
				if prices[a][t] <= 0 {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				if cur-targets[a] <= driftBand || t-lastTrade[a] < minHold {
					continue
				}
				dv := targets[a]*total - qty[a]*prices[a][t]
				qty[a] += dv / prices[a][t]
				cash += (-dv) * (1 - tradeCost)
				lastTrade[a] = t
			}
			for a := range pairs { // buys (edge-gated)
				if prices[a][t] <= 0 {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				dw := targets[a] - cur
				if dw <= driftBand || t-lastTrade[a] < minHold {
					continue
				}
				if dw*conv[a] <= edgeMult*roundTrip {
					continue
				}
				dv := dw * total
				if dv > cash {
					dv = cash
				}
				qty[a] += dv / prices[a][t]
				cash -= dv * (1 + tradeCost)
				lastTrade[a] = t
			}
		}
		v := cash
		for a := range pairs {
			v += qty[a] * prices[a][t]
		}
		eq = append(eq, point{t: times[t], v: v})
	}
	return eq
}

func mat(r, c int) [][]float64 {
	m := make([][]float64, r)
	for i := range m {
		m[i] = make([]float64, c)
	}
	return m
}

// defaultTestBands is the OOS-validated production config: equal-weighted
// RSI/SMA/EMA mean-reversion at the 3-day window with strict z (recomputed for
// the current window's matrix).
func defaultTestBands() []sigBand {
	return []sigBand{
		{sig: computeSignal("rsi", 4320, -1), zlim: 2.5, alloc: 0.34, period: 4320},
		{sig: computeSignal("sma", 4320, -1), zlim: 2.5, alloc: 0.33, period: 4320},
		{sig: computeSignal("ema", 4320, -1), zlim: 2.5, alloc: 0.33, period: 4320},
	}
}

// simulateUniverse runs the fixed config over a subset of assets (uni = global
// indices; USDT is implicit cash) with an optional 100%-BTC starting position.
func simulateUniverse(bands []sigBand, cashGate bool, edgeMult float64, minHold int, regime bool, uni []int, initBTC bool) []point {
	na, n, nb := len(pairs), len(times), len(bands)
	roundTrip := 2 * tradeCost
	alpha := make([]float64, nb)
	maxPeriod := 0.0
	for b := range bands {
		alpha[b] = 2.0 / (bands[b].period + 1.0)
		if bands[b].period > maxPeriod {
			maxPeriod = bands[b].period
		}
	}
	smooth := 2.0 / (maxPeriod + 1.0)
	meanGap := mat(nb, na)
	varGap := mat(nb, na)
	prevTarget := make([]float64, na)
	qty := make([]float64, na)
	lastTrade := make([]int, na)
	for a := range lastTrade {
		lastTrade[a] = -minHold
	}
	cash := 10000.0
	if initBTC && prices[0][0] > 0 { // BTC is pairs[0]
		qty[0] = 10000.0 / prices[0][0]
		cash = 0
	}
	eq := make([]point, 0, n)

	for t := 0; t < n; t++ {
		total := cash
		for _, a := range uni {
			total += qty[a] * prices[a][t]
		}
		raw := make([]float64, na)
		conv := make([]float64, na)
		regimeCash := regime && t < len(btcAbove) && !btcAbove[t]
		for b := range bands {
			if regimeCash {
				break
			}
			var meanSig, wSig float64
			var nv int
			for _, a := range uni {
				s := bands[b].sig[a][t]
				if math.IsNaN(s) {
					continue
				}
				meanSig += s
				nv++
				if total > 0 {
					wSig += (qty[a] * prices[a][t] / total) * s
				}
			}
			if nv > 0 {
				meanSig /= float64(nv)
			}
			if cashGate && (nv == 0 || meanSig <= 0) {
				continue
			}
			scores := make([]float64, na)
			var sum float64
			for _, a := range uni {
				s := bands[b].sig[a][t]
				if math.IsNaN(s) {
					continue
				}
				gap := s - wSig
				mg := meanGap[b][a]
				varGap[b][a] = (1 - alpha[b]) * (varGap[b][a] + alpha[b]*(gap-mg)*(gap-mg))
				meanGap[b][a] = mg + alpha[b]*(gap-mg)
				if sd := math.Sqrt(varGap[b][a]); sd > 0 {
					if z := gap / sd; z > bands[b].zlim {
						scores[a] = z - bands[b].zlim
						sum += scores[a]
					}
				}
			}
			if sum > 0 {
				for _, a := range uni {
					raw[a] += bands[b].alloc * scores[a] / sum
					conv[a] += bands[b].alloc * scores[a]
				}
			}
		}
		targets := make([]float64, na)
		for _, a := range uni {
			targets[a] = prevTarget[a] + smooth*(raw[a]-prevTarget[a])
			prevTarget[a] = targets[a]
		}
		if total > 0 {
			for _, a := range uni {
				if prices[a][t] <= 0 || t-lastTrade[a] < minHold {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				if cur-targets[a] <= driftBand {
					continue
				}
				dv := targets[a]*total - qty[a]*prices[a][t]
				qty[a] += dv / prices[a][t]
				cash += (-dv) * (1 - tradeCost)
				lastTrade[a] = t
			}
			for _, a := range uni {
				if prices[a][t] <= 0 || t-lastTrade[a] < minHold {
					continue
				}
				cur := qty[a] * prices[a][t] / total
				dw := targets[a] - cur
				if dw <= driftBand || dw*conv[a] <= edgeMult*roundTrip {
					continue
				}
				dv := dw * total
				if dv > cash {
					dv = cash
				}
				qty[a] += dv / prices[a][t]
				cash -= dv * (1 + tradeCost)
				lastTrade[a] = t
			}
		}
		v := cash
		for _, a := range uni {
			v += qty[a] * prices[a][t]
		}
		eq = append(eq, point{t: times[t], v: v})
	}
	return eq
}

// revBands / momBands build the reversion and momentum sleeves (signals
// recomputed for the current window's matrix). activeWhen sets regime gating.
func revBands(activeWhen int, alloc float64) []sigBand {
	return []sigBand{
		{sig: computeSignal("rsi", 4320, -1), zlim: 2.5, alloc: alloc * 0.34, period: 4320, activeWhen: activeWhen},
		{sig: computeSignal("sma", 4320, -1), zlim: 2.5, alloc: alloc * 0.33, period: 4320, activeWhen: activeWhen},
		{sig: computeSignal("ema", 4320, -1), zlim: 2.5, alloc: alloc * 0.33, period: 4320, activeWhen: activeWhen},
	}
}

func momBands(activeWhen int, alloc float64) []sigBand {
	return []sigBand{
		{sig: computeSignal("rsi", 1440, +1), zlim: 1.0, alloc: alloc * 0.34, period: 1440, activeWhen: activeWhen},
		{sig: computeSignal("sma", 1440, +1), zlim: 1.0, alloc: alloc * 0.33, period: 1440, activeWhen: activeWhen},
		{sig: computeSignal("ema", 1440, +1), zlim: 1.0, alloc: alloc * 0.33, period: 1440, activeWhen: activeWhen},
	}
}

// runMetaMode runs 5 progressively-refined rounds (reversion, momentum,
// regime-switch, blended core+overlay, tuned) on Q4-2024 + Q1-2025, vs
// 100% BTC and equal-weight benchmarks.
func runMetaMode(full map[string][]point) {
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	windows := []struct {
		name string
		s, e time.Time
	}{
		{"Q4-2024", d("2024-10-01"), d("2024-12-31")},
		{"Q1-2025", d("2025-01-01"), d("2025-03-31")},
	}
	type rnd struct {
		name     string
		build    func() []sigBand
		cashGate bool
		edge     float64
		regime   bool
	}
	rounds := []rnd{
		{"R1 reversion (default)", func() []sigBand { return revBands(0, 1) }, true, 4, true},
		{"R2 momentum (bull-capturer)", func() []sigBand { return momBands(0, 1) }, false, 8, false},
		{"R3 regime-switch (mom↑ / rev↓)", func() []sigBand { return append(momBands(+1, 1), revBands(-1, 1)...) }, true, 4, false},
		{"R4 rev core + mom overlay(↑)", func() []sigBand { return append(revBands(0, 0.5), momBands(+1, 0.5)...) }, true, 4, false},
		{"R5 regime-switch, strict edge", func() []sigBand { return append(momBands(+1, 1), revBands(-1, 1)...) }, true, 8, false},
	}

	out := "# sharpetilt meta-strategy rounds — full 25-asset universe, OOS Q4-2024 + Q1-2025 (1m)\n\n"
	type cell struct{ ret, sh, so float64 }
	results := map[string]map[string]cell{}
	bench := map[string][2]float64{} // window -> [btc, ew]
	for _, w := range windows {
		buildMatrix(full, w.s, w.e)
		computeBTCRegime(1440)
		scoreS, scoreE = w.s, w.e
		bench[w.name] = [2]float64{windowReturn(seriesOf("BTC"), w.s, w.e), equalWeightReturn(w.s, w.e)}
		for _, r := range rounds {
			curve := simulateCombo(r.build(), r.cashGate, r.edge, 1440, r.regime)
			if results[r.name] == nil {
				results[r.name] = map[string]cell{}
			}
			results[r.name][w.name] = cell{windowReturn(curve, w.s, w.e), windowSharpe(curve, w.s, w.e), windowSortino(curve, w.s, w.e)}
		}
	}

	out += "Benchmarks (return): "
	for _, w := range windows {
		out += fmt.Sprintf("%s BTC %+.1f%% / EW %+.1f%%   ", w.name, bench[w.name][0]*100, bench[w.name][1]*100)
	}
	out += "\n\n| Round | Q4-2024 ret (Sh/So) | Q1-2025 ret (Sh/So) |\n|---|---|---|\n"
	for _, r := range rounds {
		q4 := results[r.name]["Q4-2024"]
		q1 := results[r.name]["Q1-2025"]
		out += fmt.Sprintf("| %s | %+.2f%% (%.2f/%.2f) | %+.2f%% (%.2f/%.2f) |\n",
			r.name, q4.ret*100, q4.sh, q4.so, q1.ret*100, q1.sh, q1.so)
	}
	if err := os.WriteFile(dir+"/walkforward/meta_results.md", []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("META_DONE")
}

// revZ builds a reversion sleeve (RSI/SMA/EMA, dir -1) at a given z, period and
// total budget.
func revZ(z float64, period int, alloc float64) []sigBand {
	return []sigBand{
		{sig: computeSignal("rsi", period, -1), zlim: z, alloc: alloc * 0.34, period: float64(period)},
		{sig: computeSignal("sma", period, -1), zlim: z, alloc: alloc * 0.33, period: float64(period)},
		{sig: computeSignal("ema", period, -1), zlim: z, alloc: alloc * 0.33, period: float64(period)},
	}
}

// runMeta2 runs 5 refinement rounds (R6-R10) on the robust reversion core,
// since R1-R5 showed momentum/regime-switch fail OOS. Each round varies the
// regime gate, z, and band horizons; all evaluated OOS on Q4-2024 + Q1-2025.
func runMeta2(full map[string][]point) {
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	windows := []struct {
		name string
		s, e time.Time
	}{
		{"Q4-2024", d("2024-10-01"), d("2024-12-31")},
		{"Q1-2025", d("2025-01-01"), d("2025-03-31")},
	}
	type rnd struct {
		name         string
		build        func() []sigBand
		cashGate     bool
		edge         float64
		regime       bool
		regimePeriod int
	}
	rounds := []rnd{
		{"R6 rev + slow regime (3d BTC SMA)", func() []sigBand { return revZ(2.5, 4320, 1) }, true, 4, true, 4320},
		{"R7 rev z3.0 (more selective)", func() []sigBand { return revZ(3.0, 4320, 1) }, true, 4, true, 1440},
		{"R8 rev 3d + 1wk horizons", func() []sigBand { return append(revZ(2.5, 4320, 0.5), revZ(2.5, 10080, 0.5)...) }, true, 4, true, 1440},
		{"R9 rev cash-only (no btcRegime)", func() []sigBand { return revZ(2.5, 4320, 1) }, true, 4, false, 1440},
		{"R10 rev z2.5 + slow regime + 1wk", func() []sigBand { return append(revZ(2.5, 4320, 0.6), revZ(2.5, 10080, 0.4)...) }, true, 4, true, 4320},
	}

	type cell struct{ ret, sh, so float64 }
	results := map[string]map[string]cell{}
	bench := map[string][2]float64{}
	for _, w := range windows {
		buildMatrix(full, w.s, w.e)
		scoreS, scoreE = w.s, w.e
		bench[w.name] = [2]float64{windowReturn(seriesOf("BTC"), w.s, w.e), equalWeightReturn(w.s, w.e)}
		for _, r := range rounds {
			computeBTCRegime(r.regimePeriod)
			curve := simulateCombo(r.build(), r.cashGate, r.edge, 1440, r.regime)
			if results[r.name] == nil {
				results[r.name] = map[string]cell{}
			}
			results[r.name][w.name] = cell{windowReturn(curve, w.s, w.e), windowSharpe(curve, w.s, w.e), windowSortino(curve, w.s, w.e)}
		}
	}

	out := "# sharpetilt meta-strategy refinement rounds R6-R10 — full 25-asset universe, OOS Q4-2024 + Q1-2025\n\n"
	out += "Benchmarks (return): "
	for _, w := range windows {
		out += fmt.Sprintf("%s BTC %+.1f%% / EW %+.1f%%   ", w.name, bench[w.name][0]*100, bench[w.name][1]*100)
	}
	out += "\n\n| Round | Q4-2024 ret (Sh/So) | Q1-2025 ret (Sh/So) |\n|---|---|---|\n"
	for _, r := range rounds {
		q4 := results[r.name]["Q4-2024"]
		q1 := results[r.name]["Q1-2025"]
		out += fmt.Sprintf("| %s | %+.2f%% (%.2f/%.2f) | %+.2f%% (%.2f/%.2f) |\n",
			r.name, q4.ret*100, q4.sh, q4.so, q1.ret*100, q1.sh, q1.so)
	}
	if err := os.WriteFile(dir+"/walkforward/meta2_results.md", []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("META2_DONE")
}

// runUniverseMode runs tests (a)/(b)/(c) on Q4-2024 and Q1-2025.
func runUniverseMode(full map[string][]point) {
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	idx := map[string]int{}
	for i, p := range pairs {
		idx[p] = i
	}
	windows := []struct {
		name string
		s, e time.Time
	}{
		{"Q4-2024", d("2024-10-01"), d("2024-12-31")},
		{"Q1-2025", d("2025-01-01"), d("2025-03-31")},
	}
	uniA := []int{idx["BTC"]}
	uniB := []int{idx["BTC"], idx["SOL"]}
	uniCbig := []int{idx["BTC"], idx["ETH"], idx["SOL"], idx["XRP"], idx["AVAX"], idx["DOGE"]}
	uniCsmall := []int{idx["BTC"], idx["SOL"]}

	type row struct {
		window                 string
		sRet, sSh, sSo         float64
		bench1, bench2, bench3 float64
	}
	var a, b, c []row
	const cg, eg, mh, rg = true, 4.0, 1440, true

	for _, w := range windows {
		buildMatrix(full, w.s, w.e)
		computeBTCRegime(1440)
		scoreS, scoreE = w.s, w.e
		bands := defaultTestBands()
		btc := func() float64 { return windowReturn(seriesOf("BTC"), w.s, w.e) }
		ewOf := func(ps ...string) float64 {
			var sum float64
			for _, p := range ps {
				sum += windowReturn(seriesOf(p), w.s, w.e)
			}
			return sum / float64(len(ps))
		}
		// (a) BTC + cash, start cash
		ca := simulateUniverse(bands, cg, eg, mh, rg, uniA, false)
		a = append(a, row{w.name, windowReturn(ca, w.s, w.e), windowSharpe(ca, w.s, w.e), windowSortino(ca, w.s, w.e), btc(), 0, 0})
		// (b) BTC + SOL + cash, start cash
		cb := simulateUniverse(bands, cg, eg, mh, rg, uniB, false)
		b = append(b, row{w.name, windowReturn(cb, w.s, w.e), windowSharpe(cb, w.s, w.e), windowSortino(cb, w.s, w.e), btc(), ewOf("BTC", "SOL"), 0})
		// (c) big universe vs BTC+SOL, both start 100% BTC
		cbig := simulateUniverse(bands, cg, eg, mh, rg, uniCbig, true)
		csmall := simulateUniverse(bands, cg, eg, mh, rg, uniCsmall, true)
		c = append(c, row{w.name, windowReturn(cbig, w.s, w.e), windowSharpe(cbig, w.s, w.e), windowSortino(cbig, w.s, w.e), windowReturn(csmall, w.s, w.e), windowSharpe(csmall, w.s, w.e), windowSortino(csmall, w.s, w.e)})
	}

	out := "# sharpetilt universe tests (fixed config: RSI/SMA/EMA reversion 3d z2.5, cash, edge4x, hold1d, btcRegime)\n\n"
	out += "## (a) Strategy {BTC + USDT cash} vs 100% BTC\n\n| Window | Strat ret | Sharpe | Sortino | 100% BTC |\n|---|---|---|---|---|\n"
	for _, r := range a {
		out += fmt.Sprintf("| %s | %+.2f%% | %.2f | %.2f | %+.2f%% |\n", r.window, r.sRet*100, r.sSh, r.sSo, r.bench1*100)
	}
	out += "\n## (b) Strategy {BTC + SOL + USDT cash} vs 100% BTC vs equal-weight BTC+SOL\n\n| Window | Strat ret | Sharpe | Sortino | 100% BTC | EW BTC+SOL |\n|---|---|---|---|---|---|\n"
	for _, r := range b {
		out += fmt.Sprintf("| %s | %+.2f%% | %.2f | %.2f | %+.2f%% | %+.2f%% |\n", r.window, r.sRet*100, r.sSh, r.sSo, r.bench1*100, r.bench2*100)
	}
	out += "\n## (c) Does adding assets help? Both start 100% BTC, same config\n\n| Window | 6-asset ret (Sh/So) | BTC+SOL ret (Sh/So) | Δ return |\n|---|---|---|---|\n"
	for _, r := range c {
		out += fmt.Sprintf("| %s | %+.2f%% (%.2f/%.2f) | %+.2f%% (%.2f/%.2f) | %+.2f%% |\n", r.window, r.sRet*100, r.sSh, r.sSo, r.bench1*100, r.bench2, r.bench3, (r.sRet-r.bench1)*100)
	}
	if err := os.WriteFile(dir+"/walkforward/universe_results.md", []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("UNIVERSE_DONE")
}

// buildMatrix populates the global aligned times + per-asset price matrix from
// the sim-window slice of the cached closes.
func buildMatrix(full map[string][]point, s, e time.Time) {
	base := windowSlice(full[pairs[0]], s, e)
	times = make([]time.Time, len(base))
	for i := range base {
		times[i] = base[i].t
	}
	prices = mat(len(pairs), len(base))
	for a, b := range pairs {
		w := windowSlice(full[b], s, e)
		for i := range w {
			if i < len(base) {
				prices[a][i] = w[i].v
			}
		}
	}
}

func seriesOf(b string) []point {
	idx := -1
	for i, p := range pairs {
		if p == b {
			idx = i
		}
	}
	out := make([]point, len(times))
	for t := range times {
		out[t] = point{t: times[t], v: prices[idx][t]}
	}
	return out
}

func windowSlice(curve []point, s, e time.Time) []point {
	var w []point
	for _, p := range curve {
		if !p.t.Before(s) && !p.t.After(e) {
			w = append(w, p)
		}
	}
	return w
}

func windowReturn(curve []point, s, e time.Time) float64 {
	w := windowSlice(curve, s, e)
	if len(w) < 2 || w[0].v == 0 {
		return 0
	}
	return w[len(w)-1].v/w[0].v - 1
}

func windowSharpe(curve []point, s, e time.Time) float64 {
	w := windowSlice(curve, s, e)
	if len(w) < 3 {
		return math.Inf(-1)
	}
	var rets []float64
	for i := 1; i < len(w); i++ {
		if w[i-1].v > 0 {
			rets = append(rets, w[i].v/w[i-1].v-1)
		}
	}
	if len(rets) < 2 {
		return math.Inf(-1)
	}
	var mean float64
	for _, r := range rets {
		mean += r
	}
	mean /= float64(len(rets))
	var v float64
	for _, r := range rets {
		v += (r - mean) * (r - mean)
	}
	sd := math.Sqrt(v / float64(len(rets)))
	if sd == 0 {
		return 0
	}
	return mean / sd * math.Sqrt(525600)
}

func windowSortino(curve []point, s, e time.Time) float64 {
	w := windowSlice(curve, s, e)
	if len(w) < 3 {
		return math.Inf(-1)
	}
	var rets []float64
	for i := 1; i < len(w); i++ {
		if w[i-1].v > 0 {
			rets = append(rets, w[i].v/w[i-1].v-1)
		}
	}
	if len(rets) < 2 {
		return math.Inf(-1)
	}
	var mean, dn float64
	for _, r := range rets {
		mean += r
	}
	mean /= float64(len(rets))
	for _, r := range rets {
		if r < 0 {
			dn += r * r
		}
	}
	dd := math.Sqrt(dn / float64(len(rets)))
	if dd == 0 {
		return 0
	}
	return mean / dd * math.Sqrt(525600)
}

func equalWeightReturn(s, e time.Time) float64 {
	var sum float64
	var n int
	for _, b := range pairs {
		if b == "USDC" {
			continue
		}
		sum += windowReturn(seriesOf(b), s, e)
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func loadCloses() (map[string][]point, error) {
	out := make(map[string][]point)
	for _, b := range pairs {
		it, err := dbcandle.Series(exchangeName, b, "USDT", dbIntervalS, "spot", mustT(dataStart), mustT(dataEnd))
		if err != nil {
			return nil, err
		}
		ps := make([]point, len(it.Candles))
		for i := range it.Candles {
			ps[i] = point{t: it.Candles[i].Timestamp, v: it.Candles[i].Close}
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i].t.Before(ps[j].t) })
		out[b] = ps
	}
	return out, nil
}

func mustT(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

func ensureData() error {
	if it, err := dbcandle.Series(exchangeName, "BTC", "USDT", dbIntervalS, "spot", mustT(dataStart), mustT(dataEnd)); err == nil && len(it.Candles) > 1000 {
		return nil
	}
	if err := dbexchange.Insert(dbexchange.Details{Name: exchangeName}); err != nil {
		return fmt.Errorf("seed exchange: %w", err)
	}
	uid, err := dbexchange.UUIDByName(exchangeName)
	if err != nil {
		return err
	}
	cfg, err := config.ReadStrategyConfigFromFile(apiCfg)
	if err != nil {
		return err
	}
	cfg.StrategySettings.CustomSettings = nil // strategy params irrelevant for a data fetch
	cfg.StrategySettings.DisableUSDTracking = true
	bt, err := backtest.NewBacktesterFromConfigs(cfg, &config.BacktesterConfig{})
	if err != nil {
		return err
	}
	handlers, err := bt.DataHolder.GetAllData()
	if err != nil {
		return err
	}
	for _, h := range handlers {
		dk, ok := h.(*btkline.DataFromKline)
		if !ok || dk.Item == nil || len(dk.Item.Candles) == 0 {
			continue
		}
		item := &dbcandle.Item{ExchangeID: uid.String(), Base: dk.Item.Pair.Base.String(), Quote: dk.Item.Pair.Quote.String(), Interval: dbIntervalS, Asset: dk.Item.Asset.String()}
		for _, cd := range dk.Item.Candles {
			item.Candles = append(item.Candles, dbcandle.Candle{Timestamp: cd.Time, Open: cd.Open, High: cd.High, Low: cd.Low, Close: cd.Close, Volume: cd.Volume})
		}
		if _, err := dbcandle.Insert(item); err != nil {
			return fmt.Errorf("insert %s%s: %w", item.Base, item.Quote, err)
		}
	}
	return nil
}

// fetchConfig fetches the pairs in apiCfg over [dataStart,dataEnd] and inserts
// any not already cached for that range (per-pair guard; no BTC short-circuit).
func fetchConfig() error {
	if _, err := dbexchange.UUIDByName(exchangeName); err != nil {
		if err := dbexchange.Insert(dbexchange.Details{Name: exchangeName}); err != nil {
			return fmt.Errorf("seed exchange: %w", err)
		}
	}
	uid, err := dbexchange.UUIDByName(exchangeName)
	if err != nil {
		return err
	}
	cfg, err := config.ReadStrategyConfigFromFile(apiCfg)
	if err != nil {
		return err
	}
	cfg.StrategySettings.CustomSettings = nil
	cfg.StrategySettings.DisableUSDTracking = true
	bt, err := backtest.NewBacktesterFromConfigs(cfg, &config.BacktesterConfig{})
	if err != nil {
		return err
	}
	handlers, err := bt.DataHolder.GetAllData()
	if err != nil {
		return err
	}
	for _, h := range handlers {
		dk, ok := h.(*btkline.DataFromKline)
		if !ok || dk.Item == nil || len(dk.Item.Candles) == 0 {
			continue
		}
		base, quote := dk.Item.Pair.Base.String(), dk.Item.Pair.Quote.String()
		if it, err := dbcandle.Series(exchangeName, base, quote, dbIntervalS, "spot", mustT(dataStart), mustT(dataEnd)); err == nil && len(it.Candles) > 1000 {
			fmt.Fprintf(os.Stderr, "skip %s%s (cached)\n", base, quote)
			continue
		}
		item := &dbcandle.Item{ExchangeID: uid.String(), Base: base, Quote: quote, Interval: dbIntervalS, Asset: dk.Item.Asset.String()}
		for _, cd := range dk.Item.Candles {
			item.Candles = append(item.Candles, dbcandle.Candle{Timestamp: cd.Time, Open: cd.Open, High: cd.High, Low: cd.Low, Close: cd.Close, Volume: cd.Volume})
		}
		if _, err := dbcandle.Insert(item); err != nil {
			return fmt.Errorf("insert %s%s: %w", base, quote, err)
		}
		fmt.Fprintf(os.Stderr, "cached %s%s: %d\n", base, quote, len(item.Candles))
	}
	return nil
}

func setupDB() error {
	cfg := &database.Config{Enabled: true, Driver: database.DBSQLite, ConnectionDetails: drivers.ConnectionDetails{Database: dbFile}}
	if err := database.DB.SetConfig(cfg); err != nil {
		return err
	}
	database.DB.DataPath = dbDir
	if _, err := sqlite3.Connect(cfg.Database); err != nil {
		return err
	}
	if err := goose.Run("up", database.DB.SQL, repository.GetSQLDialect(), migrationDir, ""); err != nil {
		return err
	}
	database.DB.SetConnected(true)
	return nil
}

func setupLogger() {
	s := gctlog.GenDefaultSettings()
	off := false
	s.Enabled = &off
	_ = gctlog.SetGlobalLogConfig(s)
	_ = gctlog.SetupGlobalLogger("gct/backtester", false)
	_ = common.RegisterBacktesterSubLoggers()
}
