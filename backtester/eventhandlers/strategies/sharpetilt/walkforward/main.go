// Command walkforward brute-forces the sharpetilt hyperparameter space over a
// one-month scoring window (with warmup) using the cached 1m candles, and
// reports the top and bottom performers. Each config is up to three bands; per
// band we vary eval period, z-limit and a per-band excludeNegative flag, plus
// an allocation profile across the bands. Runs are parallelised across cores.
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
	resultsPath  = dir + "/walkforward/sweep_results.md"
	dbIntervalS  = int64(60)
	driftBand    = 0.005
	tradeCost    = 0.00075
)

var pairs = []string{"BTC", "ETH", "DOGE", "XRP", "SOL", "ZEC", "LINK", "AVAX", "USDC", "HBAR"}

// search dimensions
var (
	evalOpts  = []float64{15, 30, 60, 180, 1440, 4320}
	zOpts     = []float64{0.5, 1.0, 1.5, 2.0, 2.5}
	excOpts   = []bool{false, true}
	allocProf = []string{"equal", "incr", "decr"}
)

type point struct {
	t time.Time
	v float64
}

type band struct {
	eval, zlim, alloc float64
	excludeNeg        bool
}

type result struct {
	desc   string
	ret    float64
	sharpe float64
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
	full, err := loadCloses()
	if err != nil {
		fmt.Println("loadCloses:", err)
		os.Exit(1)
	}
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	simS, simE := d("2025-05-20"), d("2025-06-30") // includes warmup for the 4320-bar (3-day) band
	scoreS, scoreE := d("2025-06-01"), d("2025-06-30")
	closes := sliceCloses(full, simS, simE)

	configs := genConfigs()
	fmt.Fprintf(os.Stderr, "configs: %d, cores: %d\n", len(configs), runtime.NumCPU())

	results := make([]result, len(configs))
	var wg sync.WaitGroup
	jobs := make(chan int, len(configs))
	worker := func() {
		defer wg.Done()
		for idx := range jobs {
			curve := simulate(configs[idx].bands, closes)
			results[idx] = result{
				desc:   configs[idx].desc,
				ret:    windowReturn(curve, scoreS, scoreE),
				sharpe: windowSharpe(curve, scoreS, scoreE),
			}
		}
	}
	for range runtime.NumCPU() {
		wg.Add(1)
		go worker()
	}
	for i := range configs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	sort.Slice(results, func(i, j int) bool { return results[i].ret > results[j].ret })

	btc := windowReturn(closes["BTC"], scoreS, scoreE) - tradeCost
	ew := equalWeightReturn(closes, scoreS, scoreE) - tradeCost

	out := fmt.Sprintf("# sharpetilt brute-force sweep — scoring window 2025-06-01..06-30 (1m)\n\n")
	out += fmt.Sprintf("Configs evaluated: **%d**. Benchmarks over window: BTC %+.2f%%, equal-weight %+.2f%%.\n", len(configs), btc*100, ew*100)
	out += "Ranked by total return over the scoring month (Sharpe shown alongside).\n\n"
	out += "## Top 5\n\n| Rank | Return | Sharpe | Config |\n|---|---|---|---|\n"
	for i := 0; i < 5 && i < len(results); i++ {
		out += fmt.Sprintf("| %d | %+.2f%% | %.2f | %s |\n", i+1, results[i].ret*100, results[i].sharpe, results[i].desc)
	}
	out += "\n## Bottom 5\n\n| Rank | Return | Sharpe | Config |\n|---|---|---|---|\n"
	for i := 0; i < 5 && i < len(results); i++ {
		r := results[len(results)-1-i]
		out += fmt.Sprintf("| %d | %+.2f%% | %.2f | %s |\n", i+1, r.ret*100, r.sharpe, r.desc)
	}

	if err := os.WriteFile(resultsPath, []byte(out), 0o644); err != nil {
		fmt.Println("write:", err)
	}
	fmt.Print(out)
	fmt.Println("SWEEP_DONE")
}

type cfg struct {
	bands []band
	desc  string
}

// genConfigs enumerates the full search space: 1-3 bands with distinct eval
// periods (ordered short->long), each band's z-limit and excludeNeg varied
// independently, and an allocation profile across bands.
func genConfigs() []cfg {
	var out []cfg
	// 1 band
	for _, e := range evalOpts {
		for _, z := range zOpts {
			for _, x := range excOpts {
				b := band{eval: e, zlim: z, alloc: 1, excludeNeg: x}
				out = append(out, cfg{[]band{b}, descBands([]band{b}, "single")})
			}
		}
	}
	// 2 and 3 bands: distinct eval index combinations (ascending)
	ne := len(evalOpts)
	for i := 0; i < ne; i++ {
		for j := i + 1; j < ne; j++ {
			out = append(out, expand([]int{i, j})...)
			for k := j + 1; k < ne; k++ {
				out = append(out, expand([]int{i, j, k})...)
			}
		}
	}
	return out
}

// expand produces every (z, excludeNeg, allocProfile) combination for a fixed
// set of eval indices.
func expand(idx []int) []cfg {
	k := len(idx)
	var out []cfg
	zc := make([]float64, k)
	xc := make([]bool, k)
	var recZ func(p int)
	var recX func(p int, z []float64)
	recX = func(p int, z []float64) {
		if p == k {
			for _, prof := range allocProf {
				w := allocWeights(k, prof)
				bs := make([]band, k)
				for m := 0; m < k; m++ {
					bs[m] = band{eval: evalOpts[idx[m]], zlim: z[m], alloc: w[m], excludeNeg: xc[m]}
				}
				out = append(out, cfg{bs, descBands(bs, prof)})
			}
			return
		}
		for _, x := range excOpts {
			xc[p] = x
			recX(p+1, z)
		}
	}
	recZ = func(p int) {
		if p == k {
			z := make([]float64, k)
			copy(z, zc)
			recX(0, z)
			return
		}
		for _, z := range zOpts {
			zc[p] = z
			recZ(p + 1)
		}
	}
	recZ(0)
	return out
}

func allocWeights(k int, prof string) []float64 {
	w := make([]float64, k)
	switch prof {
	case "equal":
		for i := range w {
			w[i] = 1.0 / float64(k)
		}
	case "incr": // more to longer eval (later index)
		var tot float64
		for i := range w {
			w[i] = float64(i + 1)
			tot += w[i]
		}
		for i := range w {
			w[i] /= tot
		}
	case "decr": // more to shorter eval
		var tot float64
		for i := range w {
			w[i] = float64(k - i)
			tot += w[i]
		}
		for i := range w {
			w[i] /= tot
		}
	}
	return w
}

func descBands(bs []band, prof string) string {
	s := ""
	for i, b := range bs {
		if i > 0 {
			s += " + "
		}
		ex := ""
		if b.excludeNeg {
			ex = " exΘ"
		}
		s += fmt.Sprintf("%gm/z%.1f/%.0f%%%s", b.eval, b.zlim, b.alloc*100, ex)
	}
	if len(bs) > 1 {
		s += " [" + prof + "]"
	}
	return s
}

// simulate runs the generalized multi-band allocation rule over closes and
// returns the portfolio equity curve. excludeNeg is per band.
func simulate(bands []band, closes map[string][]point) []point {
	na, nb := len(pairs), len(bands)
	n := len(closes[pairs[0]])
	alpha := make([]float64, nb)
	for b := range bands {
		alpha[b] = 2.0 / (bands[b].eval + 1.0)
	}
	smooth := alpha[nb-1]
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
		for a := range pairs {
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
				if bands[b].excludeNeg && sh[a] < 0 {
					continue
				}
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
			for a := range pairs {
				if price[a] <= 0 || math.Abs(qty[a]*price[a]/total-targets[a]) <= driftBand {
					continue
				}
				if dv := targets[a]*total - qty[a]*price[a]; dv < 0 {
					qty[a] += dv / price[a]
					cash += (-dv) * (1 - tradeCost)
				}
			}
			for a := range pairs {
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

func mat(r, c int) [][]float64 {
	m := make([][]float64, r)
	for i := range m {
		m[i] = make([]float64, c)
	}
	return m
}

func sliceCloses(in map[string][]point, s, e time.Time) map[string][]point {
	out := make(map[string][]point, len(in))
	for k, v := range in {
		var w []point
		for _, p := range v {
			if !p.t.Before(s) && !p.t.After(e) {
				w = append(w, p)
			}
		}
		out[k] = w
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

func equalWeightReturn(closes map[string][]point, s, e time.Time) float64 {
	var sum float64
	var n int
	for _, b := range pairs {
		if b == "USDC" {
			continue
		}
		sum += windowReturn(closes[b], s, e)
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
		it, err := dbcandle.Series(exchangeName, b, "USDT", dbIntervalS, "spot", mustT("2025-04-01"), mustT("2025-07-01"))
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
	if it, err := dbcandle.Series(exchangeName, "BTC", "USDT", dbIntervalS, "spot", mustT("2025-04-01"), mustT("2025-07-01")); err == nil && len(it.Candles) > 1000 {
		return nil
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
