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

	description = `Multi-timeframe, Kelly-style allocator. Each asset's Sharpe is tracked as an EWMA of returns over three eval windows (short/medium/long). Each band over-weights assets whose Sharpe is significantly (z-gated) above the dollar-weighted portfolio Sharpe and controls its own slice of the capital budget — the z-limit decreases and the budget increases with eval length, so reliable long-horizon edges are sized up while fast signals still bet. Allocation is entirely Sharpe/z driven (no hard exclude); a drift band caps turnover. Requires simultaneous processing and exchange-level funding.`
)

var (
	errOnlySimultaneous = errors.New("sharpetilt only supports simultaneous processing")
	errNeedTwoAssets    = errors.New("sharpetilt requires at least two currencies")
)

// band is one timeframe in the ensemble: its EWMA eval length (in bars), the
// z-limit its assets must clear to be allocated, its share of the budget, and
// whether a negative Sharpe hard-excludes the asset from this band (per-band so
// e.g. only the long band exits on a negative Sharpe).
type band struct {
	eval, zlim, alloc float64
	excludeNeg        bool
}

// defaultBands: z-limit decreases with eval length (noisy short windows must
// clear a higher significance bar), allocation increases with eval length
// (more confidence in the slower signal => bigger bet, Kelly-style), summing
// to 1.0. Set s.bands to a single {eval, zlim, alloc: 1.0} band with
// excludeNegative=true to reproduce the original single-timeframe strategy.
var defaultBands = []band{
	{eval: 15, zlim: 2.0, alloc: 0.20},  // short  ~15 bars
	{eval: 60, zlim: 1.5, alloc: 0.30},  // medium ~60 bars
	{eval: 240, zlim: 1.0, alloc: 0.50}, // long   ~240 bars
}

// Strategy is an implementation of the Handler interface.
type Strategy struct {
	base.Strategy
	bands     []band
	driftBand float64

	// per-pair state; the EWMA slices are indexed by band.
	prevClose  map[string]float64
	bars       map[string]int
	meanRet    map[string][]float64
	varRet     map[string][]float64
	meanGap    map[string][]float64
	varGap     map[string][]float64
	prevTarget map[string]float64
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
}

// OnSimultaneousSignals tracks each asset's EWMA Sharpe across the eval bands,
// builds significance-gated target weights from every band, EWMA-smooths them
// (long band decay), and rebalances toward them through the drift band.
func (s *Strategy) OnSimultaneousSignals(d []data.Handler, f funding.IFundingTransferer, _ portfolio.Handler) ([]signal.Event, error) {
	if len(d) < 2 {
		return nil, errNeedTwoAssets
	}
	s.lazyInit()
	nb := len(s.bands)
	alpha := make([]float64, nb)
	for b := range s.bands {
		alpha[b] = 2.0 / (s.bands[b].eval + 1.0)
	}
	smooth := alpha[nb-1]

	assets := make([]asset, 0, len(d))
	var quoteAvailable, totalValue float64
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

		hasData, err := d[i].HasDataAtTime(latest.GetTime())
		if err != nil {
			return nil, err
		}
		if s.meanRet[pair] == nil {
			s.meanRet[pair] = make([]float64, nb)
			s.varRet[pair] = make([]float64, nb)
			s.meanGap[pair] = make([]float64, nb)
			s.varGap[pair] = make([]float64, nb)
		}
		if prev, ok := s.prevClose[pair]; ok && prev > 0 && price > 0 && hasData {
			r := price/prev - 1
			for b := range s.bands {
				m := s.meanRet[pair][b]
				s.varRet[pair][b] = (1 - alpha[b]) * (s.varRet[pair][b] + alpha[b]*(r-m)*(r-m))
				s.meanRet[pair][b] = m + alpha[b]*(r-m)
			}
			s.bars[pair]++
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
		assets = append(assets, asset{es: &es, pair: pair, price: price, baseQty: baseQty, baseVal: baseQty * price})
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

	// Sum significance-gated target weights across all bands.
	raw := make([]float64, len(assets))
	for b := range s.bands {
		sh := make([]float64, len(assets))
		valid := make([]bool, len(assets))
		for i := range assets {
			st := assets[i]
			if sd := math.Sqrt(s.varRet[st.pair][b]); float64(s.bars[st.pair]) >= s.bands[b].eval && sd > 0 {
				sh[i], valid[i] = s.meanRet[st.pair][b]/sd, true
			}
		}
		var pSharpe float64
		for i := range assets {
			if valid[i] {
				pSharpe += (assets[i].baseVal / totalValue) * sh[i]
			}
		}
		scores := make([]float64, len(assets))
		var sum float64
		for i := range assets {
			if !valid[i] {
				continue
			}
			gap := sh[i] - pSharpe
			mg := s.meanGap[assets[i].pair][b]
			s.varGap[assets[i].pair][b] = (1 - alpha[b]) * (s.varGap[assets[i].pair][b] + alpha[b]*(gap-mg)*(gap-mg))
			s.meanGap[assets[i].pair][b] = mg + alpha[b]*(gap-mg)
			if s.bands[b].excludeNeg && sh[i] < 0 {
				continue
			}
			if sd := math.Sqrt(s.varGap[assets[i].pair][b]); sd > 0 {
				if z := gap / sd; z > s.bands[b].zlim {
					scores[i] = z - s.bands[b].zlim
					sum += scores[i]
				}
			}
		}
		if sum > 0 {
			for i := range assets {
				raw[i] += s.bands[b].alloc * scores[i] / sum
			}
		}
	}

	for i := range assets {
		a := &assets[i]
		target := s.prevTarget[a.pair] + smooth*(raw[i]-s.prevTarget[a.pair])
		s.prevTarget[a.pair] = target
		if a.price <= 0 || math.Abs(a.baseVal/totalValue-target) <= s.driftBand {
			continue
		}
		deltaVal := target*totalValue - a.baseVal
		if deltaVal > 0 {
			a.es.SetDirection(order.Buy)
			a.es.SetBuyLimit(decimal.NewFromFloat(deltaVal / a.price))
			a.es.AppendReasonf("buy to target %.3f", target)
		} else {
			a.es.SetDirection(order.Sell)
			a.es.SetSellLimit(decimal.NewFromFloat(-deltaVal / a.price))
			a.es.AppendReasonf("trim to target %.3f", target)
		}
	}
	return collect(assets), nil
}

// collect orders signals so sells are processed before buys, freeing shared
// quote funds for buys under exchange-level funding.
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

// SetCustomSettings allows tuning the drift band. The eval bands, z-limits and
// allocations are fixed in code.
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

// SetDefaults sets the custom settings to their default values.
func (s *Strategy) SetDefaults() {
	s.bands = defaultBands
	s.driftBand = 0.005
	s.lazyInit()
}

func (s *Strategy) lazyInit() {
	if s.prevClose == nil {
		s.prevClose = make(map[string]float64)
		s.bars = make(map[string]int)
		s.meanRet = make(map[string][]float64)
		s.varRet = make(map[string][]float64)
		s.meanGap = make(map[string][]float64)
		s.varGap = make(map[string][]float64)
		s.prevTarget = make(map[string]float64)
	}
}
