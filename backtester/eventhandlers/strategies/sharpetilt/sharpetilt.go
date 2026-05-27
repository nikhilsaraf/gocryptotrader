package sharpetilt

import (
	"errors"
	"fmt"
	"math"

	"github.com/shopspring/decimal"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

const (
	// Name is the strategy name
	Name         = "sharpetilt"
	driftBandKey = "drift-band"

	description = `Multi-signal, risk-adjusted cross-sectional allocator. Each band scores assets by an indicator (Sharpe, Sortino, RSI, SMA or EMA distance — momentum or reversion) over an EWMA/rolling window, gates significance via a z-score vs the dollar-weighted portfolio signal, and distributes its budget across qualifiers. Bands are summed and EWMA-smoothed; a per-band cash gate, a buy-side edge>N*cost gate and a drift band control turnover. The default is the validated SMA momentum+reversion "straddle". Requires simultaneous processing and exchange-level funding.`
)

var (
	errOnlySimultaneous = errors.New("sharpetilt only supports simultaneous processing")
	errNeedTwoAssets    = errors.New("sharpetilt requires at least two currencies")
)

// band is one signal in the ensemble. kind in {sharpe,sortino,rsi,sma,ema};
// dir +1 = momentum, -1 = reversion (ignored by sharpe/sortino); period in
// bars; zlim is the significance gate; alloc is the band's budget share;
// excludeNeg drops an asset from the band when its signal is negative.
type band struct {
	kind       string
	period     int
	dir        int
	zlim       float64
	alloc      float64
	excludeNeg bool
}

// defaultBands is the out-of-sample-validated reversion ensemble: RSI, SMA and
// EMA mean-reversion at the 3-day window with a strict z gate, equal-weighted.
// Paired with the cash gate, 1-day min-hold and BTC-regime gate (see
// SetDefaults), this was the only family robust across both the in-sample
// (Apr-Jun 2025) and the disjoint OOS (Q1 2025 crash) windows — the naive
// un-gated straddle that topped in-sample did not generalize.
var defaultBands = []band{
	{kind: "rsi", period: 4320, dir: -1, zlim: 2.5, alloc: 0.34},
	{kind: "sma", period: 4320, dir: -1, zlim: 2.5, alloc: 0.33},
	{kind: "ema", period: 4320, dir: -1, zlim: 2.5, alloc: 0.33},
}

// bandState holds per-asset incremental indicator + z-gap state for one band.
type bandState struct {
	meanRet, varRet  float64   // sharpe/sortino
	ema              float64   // ema
	emaInit          bool      //
	win              []float64 // sma rolling window
	winSum           float64   //
	avgGain, avgLoss float64   // rsi (Wilder)
	meanGap, varGap  float64   // z-gap stats
}

// Strategy is an implementation of the Handler interface.
type Strategy struct {
	base.Strategy
	bands           []band
	cashGate        bool
	edgeMult        float64
	driftBand       float64
	minHold         int  // minimum bars between trades per asset (turnover control)
	btcRegime       bool // de-risk to cash when BTC is below its trend SMA
	btcRegimePeriod int

	prevClose  map[string]float64
	bars       map[string]int
	st         map[string][]bandState // per pair, indexed by band
	prevTarget map[string]float64
	lastTrade  map[string]int
	barIdx     int
	btcWin     []float64
	btcSum     float64
}

// Name returns the name of the strategy.
func (s *Strategy) Name() string { return Name }

// Description provides a nice overview of the strategy.
func (s *Strategy) Description() string { return description }

// OnSignal is unsupported: this strategy must reason across all assets at once.
func (s *Strategy) OnSignal(_ data.Handler, _ funding.IFundingTransferer, _ portfolio.Handler) (signal.Event, error) {
	return nil, errOnlySimultaneous
}

// SupportsSimultaneousProcessing reports that this strategy assesses all currencies together.
func (s *Strategy) SupportsSimultaneousProcessing() bool { return true }

type asset struct {
	es      *signal.Signal
	pair    string
	price   float64
	baseQty float64
	baseVal float64
	sig     []float64 // per-band signal value (NaN until warm)
}

// OnSimultaneousSignals updates each band's indicator + z-gap state, builds
// significance-gated target weights summed across bands, EWMA-smooths them, and
// rebalances through the drift + edge gates.
func (s *Strategy) OnSimultaneousSignals(d []data.Handler, f funding.IFundingTransferer, _ portfolio.Handler) ([]signal.Event, error) {
	if len(d) < 2 {
		return nil, errNeedTwoAssets
	}
	s.lazyInit()
	nb := len(s.bands)
	roundTrip := 2 * 0.00075
	alpha := make([]float64, nb)
	maxPeriod := 1
	for b := range s.bands {
		alpha[b] = 2.0 / (float64(s.bands[b].period) + 1.0)
		if s.bands[b].period > maxPeriod {
			maxPeriod = s.bands[b].period
		}
	}
	smooth := 2.0 / (float64(maxPeriod) + 1.0)

	assets := make([]asset, 0, len(d))
	var quoteAvailable, totalValue, btcPrice float64
	haveQuote := false
	for i := range d {
		es, err := s.GetBaseData(d[i])
		if err != nil {
			return nil, err
		}
		latest, err := d[i].Latest()
		if err != nil {
			return nil, err
		}
		es.SetPrice(latest.GetClosePrice())
		es.SetDirection(order.DoNothing)
		pair := es.Pair().String()
		price := latest.GetClosePrice().InexactFloat64()
		if es.Pair().Base.String() == "BTC" {
			btcPrice = price
		}
		hasData, err := d[i].HasDataAtTime(latest.GetTime())
		if err != nil {
			return nil, err
		}
		if s.st[pair] == nil {
			s.st[pair] = make([]bandState, nb)
		}
		var ret float64
		haveRet := false
		if prev, ok := s.prevClose[pair]; ok && prev > 0 && price > 0 && hasData {
			ret = price/prev - 1
			haveRet = true
			s.bars[pair]++
		}
		sig := make([]float64, nb)
		for b := range s.bands {
			sig[b] = s.updateSignal(&s.st[pair][b], s.bands[b], alpha[b], price, ret, haveRet, s.bars[pair])
		}
		if hasData && price > 0 {
			s.prevClose[pair] = price
		}
		funds, err := f.GetFundingForEvent(&es)
		if err != nil {
			return nil, err
		}
		reader, err := funds.FundReader().GetPairReader()
		if err != nil {
			return nil, err
		}
		baseQty := reader.BaseAvailable().InexactFloat64()
		assets = append(assets, asset{es: &es, pair: pair, price: price, baseQty: baseQty, baseVal: baseQty * price, sig: sig})
		totalValue += baseQty * price
		if !haveQuote {
			quoteAvailable = reader.QuoteAvailable().InexactFloat64()
			haveQuote = true
		}
	}
	totalValue += quoteAvailable
	if totalValue <= 0 {
		return collect(assets), nil
	}

	s.barIdx++
	// BTC-regime gate: maintain a rolling SMA of BTC and force de-risk to cash
	// when BTC trades below it (down-regime protection that generalised OOS).
	regimeCash := false
	if btcPrice > 0 {
		s.btcWin = append(s.btcWin, btcPrice)
		s.btcSum += btcPrice
		if len(s.btcWin) > s.btcRegimePeriod {
			s.btcSum -= s.btcWin[0]
			s.btcWin = s.btcWin[1:]
		}
		if s.btcRegime && len(s.btcWin) >= s.btcRegimePeriod && btcPrice < s.btcSum/float64(len(s.btcWin)) {
			regimeCash = true
		}
	}

	raw := make([]float64, len(assets))
	conv := make([]float64, len(assets))
	for b := range s.bands {
		if regimeCash {
			break // targets stay 0 -> de-risk to cash through the drift band
		}
		var meanSig, wSig float64
		var nv int
		for i := range assets {
			v := assets[i].sig[b]
			if math.IsNaN(v) {
				continue
			}
			meanSig += v
			nv++
			wSig += (assets[i].baseVal / totalValue) * v
		}
		if nv > 0 {
			meanSig /= float64(nv)
		}
		if s.cashGate && (nv == 0 || meanSig <= 0) {
			continue
		}
		scores := make([]float64, len(assets))
		var sum float64
		for i := range assets {
			v := assets[i].sig[b]
			if math.IsNaN(v) {
				continue
			}
			gap := v - wSig
			stt := &s.st[assets[i].pair][b]
			mg := stt.meanGap
			stt.varGap = (1 - alpha[b]) * (stt.varGap + alpha[b]*(gap-mg)*(gap-mg))
			stt.meanGap = mg + alpha[b]*(gap-mg)
			if s.bands[b].excludeNeg && v < 0 {
				continue
			}
			if sd := math.Sqrt(stt.varGap); sd > 0 {
				if z := gap / sd; z > s.bands[b].zlim {
					scores[i] = z - s.bands[b].zlim
					sum += scores[i]
				}
			}
		}
		if sum > 0 {
			for i := range assets {
				raw[i] += s.bands[b].alloc * scores[i] / sum
				conv[i] += s.bands[b].alloc * scores[i]
			}
		}
	}

	for i := range assets {
		a := &assets[i]
		target := s.prevTarget[a.pair] + smooth*(raw[i]-s.prevTarget[a.pair])
		s.prevTarget[a.pair] = target
		if a.price <= 0 {
			continue
		}
		cur := a.baseVal / totalValue
		dw := target - cur
		if math.Abs(dw) <= s.driftBand || s.barIdx-s.lastTrade[a.pair] < s.minHold {
			continue
		}
		if dw < 0 { // de-risk: never edge-gated
			a.es.SetDirection(order.Sell)
			a.es.SetSellLimit(decimal.NewFromFloat(-dw * totalValue / a.price))
			a.es.AppendReasonf("trim to %.3f", target)
			s.lastTrade[a.pair] = s.barIdx
			continue
		}
		if dw*conv[i] <= s.edgeMult*roundTrip { // buy edge gate
			continue
		}
		a.es.SetDirection(order.Buy)
		a.es.SetBuyLimit(decimal.NewFromFloat(dw * totalValue / a.price))
		a.es.AppendReasonf("buy to %.3f", target)
		s.lastTrade[a.pair] = s.barIdx
	}
	return collect(assets), nil
}

// updateSignal advances one band's indicator state for an asset and returns the
// centred signal (>0 bullish), or NaN until the period has warmed up.
func (s *Strategy) updateSignal(st *bandState, b band, alpha, price, ret float64, haveRet bool, bars int) float64 {
	switch b.kind {
	case "sharpe", "sortino":
		if haveRet {
			pm := st.meanRet
			if b.kind == "sortino" {
				dn := 0.0
				if ret < 0 {
					dn = ret
				}
				st.varRet = (1 - alpha) * (st.varRet + alpha*dn*dn)
			} else {
				st.varRet = (1 - alpha) * (st.varRet + alpha*(ret-pm)*(ret-pm))
			}
			st.meanRet = pm + alpha*(ret-pm)
		}
		if bars >= b.period {
			if sd := math.Sqrt(st.varRet); sd > 0 {
				return st.meanRet / sd
			}
		}
	case "ema":
		if !st.emaInit && price > 0 {
			st.ema, st.emaInit = price, true
		} else if price > 0 {
			st.ema += alpha * (price - st.ema)
		}
		if bars >= b.period && st.ema > 0 {
			return float64(b.dir) * (price/st.ema - 1)
		}
	case "sma":
		st.win = append(st.win, price)
		st.winSum += price
		if len(st.win) > b.period {
			st.winSum -= st.win[0]
			st.win = st.win[1:]
		}
		if len(st.win) >= b.period {
			sma := st.winSum / float64(b.period)
			if sma > 0 {
				return float64(b.dir) * (price/sma - 1)
			}
		}
	case "rsi":
		if haveRet {
			g, l := 0.0, 0.0
			if ret > 0 {
				g = ret
			} else {
				l = -ret
			}
			wa := 1.0 / float64(b.period)
			st.avgGain += wa * (g - st.avgGain)
			st.avgLoss += wa * (l - st.avgLoss)
		}
		if bars >= b.period {
			rsi := 100.0
			if st.avgLoss > 0 {
				rsi = 100 - 100/(1+st.avgGain/st.avgLoss)
			}
			return float64(b.dir) * (rsi - 50)
		}
	}
	return math.NaN()
}

// collect orders signals so sells are processed before buys (frees shared quote
// funds for buys under exchange-level funding).
func collect(assets []asset) []signal.Event {
	resp := make([]signal.Event, 0, len(assets))
	for _, want := range []order.Side{order.Sell, order.Buy} {
		for i := range assets {
			if assets[i].es.GetDirection() == want {
				resp = append(resp, assets[i].es)
			}
		}
	}
	for i := range assets {
		if dirn := assets[i].es.GetDirection(); dirn != order.Sell && dirn != order.Buy {
			resp = append(resp, assets[i].es)
		}
	}
	return resp
}

// SetCustomSettings allows tuning the drift band. Bands, cash gate and edge
// multiplier are configured in code (SetDefaults) for now.
func (s *Strategy) SetCustomSettings(customSettings map[string]any) error {
	for k, v := range customSettings {
		f, ok := v.(float64)
		if !ok {
			return fmt.Errorf("%w %v must be a number: %v", base.ErrInvalidCustomSettings, k, v)
		}
		switch k {
		case driftBandKey:
			if f < 0 || f > 1 {
				return fmt.Errorf("%w drift-band must be in [0,1]: %v", base.ErrInvalidCustomSettings, v)
			}
			s.driftBand = f
		default:
			return fmt.Errorf("%w unrecognised custom setting key %v with value %v", base.ErrInvalidCustomSettings, k, v)
		}
	}
	return nil
}

// SetDefaults sets the strategy to the OOS-validated regime-gated reversion
// ensemble: equal-weighted RSI/SMA/EMA mean-reversion (3-day, z2.5) with the
// cash gate, edge gate, a 1-day min-hold and the BTC-regime gate.
func (s *Strategy) SetDefaults() {
	s.bands = defaultBands
	s.cashGate = true
	s.edgeMult = 4
	s.driftBand = 0.005
	s.minHold = 1440
	s.btcRegime = true
	s.btcRegimePeriod = 1440
	s.lazyInit()
}

func (s *Strategy) lazyInit() {
	if s.prevClose == nil {
		s.prevClose = make(map[string]float64)
		s.bars = make(map[string]int)
		s.st = make(map[string][]bandState)
		s.prevTarget = make(map[string]float64)
		s.lastTrade = make(map[string]int)
	}
}
