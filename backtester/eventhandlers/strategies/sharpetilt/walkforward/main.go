// Command walkforward runs a walk-forward backtest of the sharpetilt strategy.
// It fetches 1m candles for the universe once into a local sqlite cache, then
// runs every (eval-period, z-threshold) combination offline over the full
// window, slices each equity curve into train/test folds, picks the best
// combo per fold by in-sample Sharpe, and scores it out-of-sample against two
// benchmarks (100% BTC and equal-weight buy-and-hold).
package main

import (
	"fmt"
	"math"
	"os"
	"sort"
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
	resultsPath  = dir + "/walkforward/walkforward_results.md"
	dbIntervalS  = int64(60)          // gct stores candle interval in seconds
)

var pairs = []string{"BTC", "ETH", "DOGE", "XRP", "SOL", "ZEC", "LINK", "AVAX", "USDC", "HBAR"}

type point struct {
	t time.Time
	v float64
}

type combo struct{ eval, z float64 }

func (c combo) String() string { return fmt.Sprintf("eval=%g/z=%g", c.eval, c.z) }

func main() {
	setupLogger()
	if err := setupDB(); err != nil {
		fmt.Println("setupDB:", err)
		os.Exit(1)
	}
	if err := ensureData(); err != nil {
		fmt.Println("ensureData:", err)
		os.Exit(1)
	}
	closes, err := loadCloses()
	if err != nil {
		fmt.Println("loadCloses:", err)
		os.Exit(1)
	}

	var combos []combo
	for _, e := range []float64{15, 30, 60, 180, 1440} {
		for _, z := range []float64{0.5, 1.0, 1.5, 2.0, 2.5} {
			combos = append(combos, combo{e, z})
		}
	}

	curves := make([][]point, len(combos))
	for i, c := range combos {
		curves[i] = simulate(c, closes)
		fmt.Fprintf(os.Stderr, "combo %s: pts=%d final=%.0f\n", c, len(curves[i]), last(curves[i]))
	}

	type fold struct {
		name               string
		trS, trE, teS, teE time.Time
	}
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	folds := []fold{
		{"F1", d("2025-04-01"), d("2025-04-28"), d("2025-04-29"), d("2025-05-12")},
		{"F2", d("2025-04-15"), d("2025-05-12"), d("2025-05-13"), d("2025-05-26")},
		{"F3", d("2025-04-29"), d("2025-05-26"), d("2025-05-27"), d("2025-06-09")},
		{"F4", d("2025-05-13"), d("2025-06-09"), d("2025-06-10"), d("2025-06-23")},
		{"F5", d("2025-05-27"), d("2025-06-23"), d("2025-06-24"), d("2025-06-30")},
	}

	out := "| Fold | Train | Test | Chosen | TrainSharpe | TestRet | TestSharpe | BTC | EqualWt | Beat both? |\n"
	out += "|---|---|---|---|---|---|---|---|---|---|\n"
	wf, btc, ew := 1.0, 1.0, 1.0
	for _, fo := range folds {
		bestI, bestTr := -1, math.Inf(-1)
		for i := range combos {
			if s := windowSharpe(curves[i], fo.trS, fo.trE); s > bestTr {
				bestTr, bestI = s, i
			}
		}
		tRet := windowReturn(curves[bestI], fo.teS, fo.teE)
		tSh := windowSharpe(curves[bestI], fo.teS, fo.teE)
		bRet := windowReturn(closes["BTC"], fo.teS, fo.teE) - 0.00075
		eRet := equalWeightReturn(closes, fo.teS, fo.teE) - 0.00075
		wf *= 1 + tRet
		btc *= 1 + bRet
		ew *= 1 + eRet
		beat := "no"
		if tRet > bRet && tRet > eRet {
			beat = "YES"
		}
		out += fmt.Sprintf("| %s | %s..%s | %s..%s | %s | %.2f | %+.2f%% | %.2f | %+.2f%% | %+.2f%% | %s |\n",
			fo.name, fo.trS.Format("01-02"), fo.trE.Format("01-02"), fo.teS.Format("01-02"), fo.teE.Format("01-02"),
			combos[bestI], bestTr, tRet*100, tSh, bRet*100, eRet*100, beat)
	}
	out += fmt.Sprintf("\n**Chained out-of-sample: strategy %+.2f%% · BTC %+.2f%% · equal-weight %+.2f%%**\n",
		(wf-1)*100, (btc-1)*100, (ew-1)*100)
	if err := os.WriteFile(resultsPath, []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("WF_DONE")
}

func last(p []point) float64 {
	if len(p) == 0 {
		return 0
	}
	return p[len(p)-1].v
}

const driftBand = 0.005 // 0.5%, fixed (not swept)
const tradeCost = 0.00075 // 0.075%/side ≡ 0.15% round-trip spread

// simulate runs a fast in-memory backtest of the sharpetilt allocation rule
// over the cached closes for one (eval, z) combo, returning the portfolio
// equity curve. It mirrors the committed sharpetilt strategy: EWMA Sharpe per
// asset, dollar-weighted portfolio Sharpe, z-gated excess targets with EWMA
// smoothing, negative-Sharpe exit, and a drift band, with per-side cost on
// every trade. USDT is implicit cash; USDC is a tradeable near-cash asset.
func simulate(c combo, closes map[string][]point) []point {
	na := len(pairs)
	n := len(closes[pairs[0]])
	alpha := 2.0 / (c.eval + 1.0)
	meanRet := make([]float64, na)
	varRet := make([]float64, na)
	meanGap := make([]float64, na)
	varGap := make([]float64, na)
	prevTarget := make([]float64, na)
	prevClose := make([]float64, na)
	havePrev := make([]bool, na)
	bars := make([]int, na)
	qty := make([]float64, na)
	cash := 10000.0
	eq := make([]point, 0, n)

	for t := 0; t < n; t++ {
		price := make([]float64, na)
		for a := range pairs {
			price[a] = closes[pairs[a]][t].v
		}
		sharpe := make([]float64, na)
		valid := make([]bool, na)
		for a := range pairs {
			p := price[a]
			if havePrev[a] && prevClose[a] > 0 && p > 0 {
				r := p/prevClose[a] - 1
				m := meanRet[a]
				varRet[a] = (1 - alpha) * (varRet[a] + alpha*(r-m)*(r-m))
				meanRet[a] = m + alpha*(r-m)
				bars[a]++
			}
			if p > 0 {
				prevClose[a], havePrev[a] = p, true
			}
			if sd := math.Sqrt(varRet[a]); float64(bars[a]) >= c.eval && sd > 0 {
				sharpe[a], valid[a] = meanRet[a]/sd, true
			}
		}
		total := cash
		for a := range pairs {
			total += qty[a] * price[a]
		}
		var pSharpe float64
		if total > 0 {
			for a := range pairs {
				if valid[a] {
					pSharpe += (qty[a] * price[a] / total) * sharpe[a]
				}
			}
		}
		scores := make([]float64, na)
		var sum float64
		for a := range pairs {
			if !valid[a] {
				continue
			}
			gap := sharpe[a] - pSharpe
			mg := meanGap[a]
			varGap[a] = (1 - alpha) * (varGap[a] + alpha*(gap-mg)*(gap-mg))
			meanGap[a] = mg + alpha*(gap-mg)
			if sharpe[a] < 0 {
				continue
			}
			if sd := math.Sqrt(varGap[a]); sd > 0 {
				if z := gap / sd; z > c.z {
					scores[a] = z - c.z
					sum += scores[a]
				}
			}
		}
		targets := make([]float64, na)
		for a := range pairs {
			raw := 0.0
			if sum > 0 {
				raw = scores[a] / sum
			}
			targets[a] = prevTarget[a] + alpha*(raw-prevTarget[a])
			prevTarget[a] = targets[a]
		}
		if total > 0 {
			for a := range pairs { // sells first to free cash
				if price[a] <= 0 || math.Abs(qty[a]*price[a]/total-targets[a]) <= driftBand {
					continue
				}
				if dv := targets[a]*total - qty[a]*price[a]; dv < 0 {
					qty[a] += dv / price[a]
					cash += (-dv) * (1 - tradeCost)
				}
			}
			for a := range pairs { // then buys
				if price[a] <= 0 || math.Abs(qty[a]*price[a]/total-targets[a]) <= driftBand {
					continue
				}
				if dv := targets[a]*total - qty[a]*price[a]; dv > 0 {
					if dv > cash {
						dv = cash
					}
					qty[a] += dv / price[a]
					cash -= dv * (1 + tradeCost)
				}
			}
		}
		v := cash
		for a := range pairs {
			v += qty[a] * price[a]
		}
		eq = append(eq, point{t: closes[pairs[0]][t].t, v: v})
	}
	return eq
}

func tparse(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

// ensureData fetches the universe once via API and inserts it into the DB cache.
func ensureData() error {
	if it, err := dbcandle.Series(exchangeName, "BTC", "USDT", dbIntervalS, "spot", tparse("2025-04-01"), tparse("2025-07-01")); err == nil && len(it.Candles) > 1000 {
		return nil // already cached
	}
	if err := dbexchange.Insert(dbexchange.Details{Name: exchangeName}); err != nil {
		return fmt.Errorf("seed exchange: %w", err)
	}
	uid, err := dbexchange.UUIDByName(exchangeName)
	if err != nil {
		return err
	}
	cfg, err := config.ReadStrategyConfigFromFile(apiTemplate)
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
	for _, h := range handlers {
		dk, ok := h.(*btkline.DataFromKline)
		if !ok || dk.Item == nil || len(dk.Item.Candles) == 0 {
			continue
		}
		item := &dbcandle.Item{
			ExchangeID: uid.String(),
			Base:       dk.Item.Pair.Base.String(),
			Quote:      dk.Item.Pair.Quote.String(),
			Interval:   dbIntervalS,
			Asset:      dk.Item.Asset.String(),
		}
		for _, cd := range dk.Item.Candles {
			item.Candles = append(item.Candles, dbcandle.Candle{
				Timestamp: cd.Time, Open: cd.Open, High: cd.High, Low: cd.Low, Close: cd.Close, Volume: cd.Volume,
			})
		}
		if _, err := dbcandle.Insert(item); err != nil {
			return fmt.Errorf("insert %s%s: %w", item.Base, item.Quote, err)
		}
		fmt.Fprintf(os.Stderr, "cached %s%s: %d candles\n", item.Base, item.Quote, len(item.Candles))
	}
	return nil
}

// loadCloses reads each pair's close series from the DB for benchmarks.
func loadCloses() (map[string][]point, error) {
	out := make(map[string][]point)
	for _, b := range pairs {
		it, err := dbcandle.Series(exchangeName, b, "USDT", dbIntervalS, "spot", tparse("2025-04-01"), tparse("2025-07-01"))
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

func equalWeightReturn(closes map[string][]point, s, e time.Time) float64 {
	var sum float64
	var n int
	for _, b := range pairs {
		if b == "USDC" {
			continue // exclude the stable from the risk-basket benchmark
		}
		r := windowReturn(closes[b], s, e)
		sum += r
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// windowSharpe is the annualised Sharpe of per-bar returns within the window.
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
	return mean / sd * math.Sqrt(525600) // annualise from 1m bars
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
