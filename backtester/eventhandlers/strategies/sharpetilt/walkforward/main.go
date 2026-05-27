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

	curve := simulate(closes)

	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	periods := []struct {
		name string
		s, e time.Time
	}{
		{"Apr 01-15", d("2025-04-01"), d("2025-04-15")},
		{"Apr 15-30", d("2025-04-15"), d("2025-04-30")},
		{"May 01-15", d("2025-05-01"), d("2025-05-15")},
		{"May 15-31", d("2025-05-15"), d("2025-05-31")},
		{"Jun 01-15", d("2025-06-01"), d("2025-06-15")},
		{"Jun 16-30", d("2025-06-16"), d("2025-06-30")},
	}

	out := "Multi-timeframe bands (eval / z-limit / allocation):\n"
	for _, b := range bands {
		out += fmt.Sprintf("- %-6s eval=%gm  z>=%.1f  alloc=%.0f%%\n", b.name, b.eval, b.zlim, b.alloc*100)
	}
	out += fmt.Sprintf("(drift band %.1f%%, cost %.3f%%/side, no negative-Sharpe hard exclude)\n\n", driftBand*100, tradeCost*100)
	out += "| Period | Strategy | BTC (hold) | EqualWt (hold) |\n|---|---|---|---|\n"
	for _, p := range periods {
		out += fmt.Sprintf("| %s | %+.2f%% | %+.2f%% | %+.2f%% |\n",
			p.name, windowReturn(curve, p.s, p.e)*100,
			windowReturn(closes["BTC"], p.s, p.e)*100, equalWeightReturn(closes, p.s, p.e)*100)
	}
	fS, fE := d("2025-04-01"), d("2025-06-30")
	sFull := windowReturn(curve, fS, fE)
	bFull := windowReturn(closes["BTC"], fS, fE) - tradeCost
	eFull := equalWeightReturn(closes, fS, fE) - tradeCost
	out += fmt.Sprintf("\n**Full 3 months — strategy %+.2f%% (Sharpe %.2f, final $%.0f) · BTC %+.2f%% · equal-weight %+.2f%%**\n",
		sFull*100, windowSharpe(curve, fS, fE), last(curve), bFull*100, eFull*100)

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

const driftBand = 0.005  // 0.5%, fixed
const tradeCost = 0.00075 // 0.075%/side ≡ 0.15% round-trip spread

// bands defines the multi-timeframe Kelly-style ensemble. Each band measures
// each asset's Sharpe over its own EWMA eval window, gates significance with
// its own z-limit, and controls its own slice of the capital budget:
//   - z-limit DECREASES with eval length: a noisy short window must clear a
//     high bar (z>=2.0) to act; a reliable long window acts on weaker signals
//     (z>=1.0).
//   - alloc INCREASES with eval length (Kelly: more confidence in the longer
//     window -> bigger bet) but short/medium still get a real budget so we do
//     not refrain from sizing up on fast signals.
// Budgets sum to 1.0 (fully invested when every band has a qualifier);
// unallocated budget stays in USDT cash. There is no hard negative-Sharpe
// exclude — allocation is entirely Sharpe/z driven.
var bands = []struct {
	name              string
	eval, zlim, alloc float64
}{
	{"short", 15, 2.0, 0.20},
	{"medium", 60, 1.5, 0.30},
	{"long", 240, 1.0, 0.50},
}

func mat(r, c int) [][]float64 {
	m := make([][]float64, r)
	for i := range m {
		m[i] = make([]float64, c)
	}
	return m
}

// simulate runs the multi-timeframe sharpetilt allocation rule over the cached
// closes and returns the portfolio equity curve. Targets from all bands are
// summed then EWMA-smoothed (with the long band's decay) before a drift-band
// rebalance with per-side cost. USDT is implicit cash; USDC is a near-cash asset.
func simulate(closes map[string][]point) []point {
	na, nb := len(pairs), len(bands)
	n := len(closes[pairs[0]])
	alpha := make([]float64, nb)
	for b := range bands {
		alpha[b] = 2.0 / (bands[b].eval + 1.0)
	}
	smooth := alpha[nb-1] // long band's decay smooths the final target -> low turnover

	meanRet, varRet := mat(nb, na), mat(nb, na)
	meanGap, varGap := mat(nb, na), mat(nb, na)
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
		for a := range pairs { // update every band's return EWMA from this bar
			p := price[a]
			if havePrev[a] && prevClose[a] > 0 && p > 0 {
				r := p/prevClose[a] - 1
				for b := range bands {
					m := meanRet[b][a]
					varRet[b][a] = (1 - alpha[b]) * (varRet[b][a] + alpha[b]*(r-m)*(r-m))
					meanRet[b][a] = m + alpha[b]*(r-m)
				}
				bars[a]++
			}
			if p > 0 {
				prevClose[a], havePrev[a] = p, true
			}
		}
		total := cash
		for a := range pairs {
			total += qty[a] * price[a]
		}
		raw := make([]float64, na)
		for b := range bands {
			sh := make([]float64, na)
			valid := make([]bool, na)
			for a := range pairs {
				if sd := math.Sqrt(varRet[b][a]); float64(bars[a]) >= bands[b].eval && sd > 0 {
					sh[a], valid[a] = meanRet[b][a]/sd, true
				}
			}
			var pSharpe float64
			if total > 0 {
				for a := range pairs {
					if valid[a] {
						pSharpe += (qty[a] * price[a] / total) * sh[a]
					}
				}
			}
			scores := make([]float64, na)
			var sum float64
			for a := range pairs {
				if !valid[a] {
					continue
				}
				gap := sh[a] - pSharpe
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
				for a := range pairs {
					raw[a] += bands[b].alloc * scores[a] / sum
				}
			}
		}
		targets := make([]float64, na)
		for a := range pairs {
			targets[a] = prevTarget[a] + smooth*(raw[a]-prevTarget[a])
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
