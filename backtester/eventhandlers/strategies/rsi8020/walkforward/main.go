// Command walkforward runs a walk-forward optimisation of the rsi8020 strategy
// on binance BTC/USDT daily candles. It fetches candles once into a CSV, then
// for each fold selects the parameter set with the best in-sample (train)
// Sharpe and evaluates it on the immediately following out-of-sample (test)
// window. Indicator warmup is correct because every parameter set is run over
// the full history and the resulting equity curve is sliced per window.
package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/config"
	btkline "github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	backtest "github.com/thrasher-corp/gocryptotrader/backtester/engine"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/statistics"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	gctlog "github.com/thrasher-corp/gocryptotrader/log"
)

const (
	dir          = "/tmp/backtest-gocryptotrader/rsi-worktree/backtester/eventhandlers/strategies/rsi8020"
	csvPath      = dir + "/walkforward/btcusdt_1d_2021_2026.csv"
	templatePath = dir + "/../../../config/strategyexamples/rsi8020-btc-2021-2026-binance.strat"
	resultsPath  = dir + "/walkforward/walkforward_results.md"
)

type point struct {
	t time.Time
	v float64
}

type combo struct {
	rsiLow float64
	sma    float64
	tHigh  float64
}

func (c combo) String() string {
	return fmt.Sprintf("rsiLow=%g/sma=%g/tgt=%g", c.rsiLow, c.sma, c.tHigh)
}

func main() {
	setupLogger()
	if err := ensureCSV(); err != nil {
		fmt.Println("ensureCSV:", err)
		os.Exit(1)
	}
	closes, err := loadCSVCloses()
	if err != nil {
		fmt.Println("loadCSVCloses:", err)
		os.Exit(1)
	}

	var combos []combo
	for _, rl := range []float64{25, 30, 35} {
		for _, sma := range []float64{100, 150, 200} {
			for _, th := range []float64{0.8, 1.0} {
				combos = append(combos, combo{rl, sma, th})
			}
		}
	}

	curves := make([][]point, len(combos))
	for i, c := range combos {
		curves[i], err = runEquity(c)
		if err != nil {
			fmt.Printf("runEquity %v: %v\n", c, err)
			os.Exit(1)
		}
	}

	type fold struct {
		name               string
		trS, trE, teS, teE time.Time
	}
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	folds := []fold{
		{"F1", d("2021-07-01"), d("2023-06-30"), d("2023-07-01"), d("2023-12-31")},
		{"F2", d("2022-01-01"), d("2023-12-31"), d("2024-01-01"), d("2024-06-30")},
		{"F3", d("2022-07-01"), d("2024-06-30"), d("2024-07-01"), d("2024-12-31")},
		{"F4", d("2023-01-01"), d("2024-12-31"), d("2025-01-01"), d("2025-06-30")},
		{"F5", d("2023-07-01"), d("2025-06-30"), d("2025-07-01"), d("2025-12-31")},
		{"F6", d("2024-01-01"), d("2025-12-31"), d("2026-01-01"), d("2026-03-31")},
	}

	out := "| Fold | Train | Test | Chosen params | TrainSharpe | TestRet | TestSharpe | BTCtest | Beat? |\n"
	out += "|---|---|---|---|---|---|---|---|---|\n"
	wfEquity, btcEquity := 1.0, 1.0
	for _, fo := range folds {
		bestI, bestTrain := -1, math.Inf(-1)
		for i := range combos {
			tr := windowSharpe(curves[i], fo.trS, fo.trE)
			if tr > bestTrain {
				bestTrain, bestI = tr, i
			}
		}
		testRet := windowReturn(curves[bestI], fo.teS, fo.teE)
		testSharpe := windowSharpe(curves[bestI], fo.teS, fo.teE)
		btcRet := windowReturn(closes, fo.teS, fo.teE)
		wfEquity *= 1 + testRet
		btcEquity *= 1 + btcRet
		beat := "no"
		if testRet > btcRet {
			beat = "YES"
		}
		out += fmt.Sprintf("| %s | %s..%s | %s..%s | %s | %.2f | %+.1f%% | %.2f | %+.1f%% | %s |\n",
			fo.name, fo.trS.Format("2006-01"), fo.trE.Format("2006-01"),
			fo.teS.Format("2006-01"), fo.teE.Format("2006-01"),
			combos[bestI], bestTrain, testRet*100, testSharpe, btcRet*100, beat)
	}
	out += fmt.Sprintf("\n**Chained out-of-sample 2023-07..2026-03: strategy %+.1f%% vs BTC buy-and-hold %+.1f%%**\n",
		(wfEquity-1)*100, (btcEquity-1)*100)

	if err := os.WriteFile(resultsPath, []byte(out), 0o644); err != nil {
		fmt.Println("write results:", err)
		os.Exit(1)
	}
	fmt.Print(out)
	fmt.Println("WF_DONE")
}

// runEquity runs a single full-history backtest for the parameter set and
// returns the daily equity curve (total portfolio value in USDT).
func runEquity(c combo) ([]point, error) {
	cfg, err := baseConfig()
	if err != nil {
		return nil, err
	}
	cfg.StrategySettings.CustomSettings = map[string]any{
		"rsi-period":             14.0,
		"rsi-high":               70.0,
		"rsi-low":                c.rsiLow,
		"target-allocation-high": c.tHigh,
		"target-allocation-low":  0.2,
		"trend-sma-period":       c.sma,
		"trend-band":             0.05,
	}
	bt, err := backtest.NewBacktesterFromConfigs(cfg, &config.BacktesterConfig{})
	if err != nil {
		return nil, err
	}
	if err = bt.ExecuteStrategy(true); err != nil {
		return nil, err
	}
	stats, ok := bt.Statistic.(*statistics.Statistic)
	if !ok {
		return nil, fmt.Errorf("unexpected statistics type")
	}
	var evs []statistics.DataAtOffset
	for _, cps := range stats.ExchangeAssetPairStatistics {
		evs = cps.Events
		break
	}
	if len(evs) == 0 {
		return nil, fmt.Errorf("no events in statistics")
	}
	curve := make([]point, 0, len(evs))
	for i := range evs {
		curve = append(curve, point{t: evs[i].Time, v: evs[i].Holdings.TotalValue.InexactFloat64()})
	}
	return curve, nil
}

// baseConfig reads the template and points it at the local CSV with USD
// tracking disabled (single BTC/USDT data handler, deterministic, offline).
func baseConfig() (*config.Config, error) {
	cfg, err := config.ReadStrategyConfigFromFile(templatePath)
	if err != nil {
		return nil, err
	}
	cfg.DataSettings.APIData = nil
	cfg.DataSettings.LiveData = nil
	cfg.DataSettings.DatabaseData = nil
	cfg.DataSettings.Interval = kline.OneDay
	cfg.DataSettings.CSVData = &config.CSVData{FullPath: csvPath}
	cfg.StrategySettings.DisableUSDTracking = true
	return cfg, nil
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

// windowSharpe is the annualised Sharpe of daily returns within the window.
func windowSharpe(curve []point, s, e time.Time) float64 {
	w := windowSlice(curve, s, e)
	if len(w) < 3 {
		return math.Inf(-1)
	}
	rets := make([]float64, 0, len(w)-1)
	for i := 1; i < len(w); i++ {
		if w[i-1].v == 0 {
			continue
		}
		rets = append(rets, w[i].v/w[i-1].v-1)
	}
	var mean float64
	for _, r := range rets {
		mean += r
	}
	mean /= float64(len(rets))
	var variance float64
	for _, r := range rets {
		variance += (r - mean) * (r - mean)
	}
	variance /= float64(len(rets))
	sd := math.Sqrt(variance)
	if sd == 0 {
		return 0
	}
	return mean / sd * math.Sqrt(365)
}

// ensureCSV fetches candles once via the API-backed template and writes them to
// csvPath as time,volume,open,high,low,close.
func ensureCSV() error {
	if _, err := os.Stat(csvPath); err == nil {
		return nil
	}
	cfg, err := config.ReadStrategyConfigFromFile(templatePath)
	if err != nil {
		return err
	}
	cfg.StrategySettings.DisableUSDTracking = true
	bt, err := backtest.NewBacktesterFromConfigs(cfg, &config.BacktesterConfig{})
	if err != nil {
		return err
	}
	handlers, err := bt.DataHolder.GetAllData()
	if err != nil {
		return err
	}
	var candles []kline.Candle
	for _, h := range handlers {
		dk, ok := h.(*btkline.DataFromKline)
		if !ok || dk.Item == nil {
			continue
		}
		if dk.Item.Pair.Base.String() == "BTC" && dk.Item.Pair.Quote.String() == "USDT" {
			candles = dk.Item.Candles
			break
		}
	}
	if len(candles) == 0 {
		return fmt.Errorf("no BTC/USDT candles found")
	}
	sort.Slice(candles, func(i, j int) bool { return candles[i].Time.Before(candles[j].Time) })
	f, err := os.Create(csvPath)
	if err != nil {
		return err
	}
	defer f.Close()
	ff := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	for _, cd := range candles {
		if _, err = fmt.Fprintf(f, "%d,%s,%s,%s,%s,%s\n",
			cd.Time.Unix(), ff(cd.Volume), ff(cd.Open), ff(cd.High), ff(cd.Low), ff(cd.Close)); err != nil {
			return err
		}
	}
	return nil
}

// loadCSVCloses reads the candle CSV into a close-price "equity" curve so BTC
// buy-and-hold can be sliced with the same window helpers.
func loadCSVCloses() ([]point, error) {
	b, err := os.ReadFile(csvPath)
	if err != nil {
		return nil, err
	}
	var pts []point
	for _, line := range splitLines(string(b)) {
		if line == "" {
			continue
		}
		cols := splitComma(line)
		if len(cols) < 6 {
			continue
		}
		sec, err1 := strconv.ParseInt(cols[0], 10, 64)
		cl, err2 := strconv.ParseFloat(cols[5], 64)
		if err1 != nil || err2 != nil {
			continue
		}
		pts = append(pts, point{t: time.Unix(sec, 0).UTC(), v: cl})
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].t.Before(pts[j].t) })
	return pts, nil
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	out = append(out, cur)
	return out
}

func splitComma(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	out = append(out, cur)
	return out
}

func setupLogger() {
	s := gctlog.GenDefaultSettings()
	off := false
	s.Enabled = &off
	_ = gctlog.SetGlobalLogConfig(s)
	_ = gctlog.SetupGlobalLogger("gct/backtester", false)
	_ = common.RegisterBacktesterSubLoggers()
}
