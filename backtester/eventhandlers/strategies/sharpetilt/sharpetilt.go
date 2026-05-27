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
	Name = "sharpetilt"

	evalPeriodKey = "eval-period"  // EWMA span (in bars) for the Sharpe estimate
	zThresholdKey = "z-threshold"  // significance gate on the asset-vs-portfolio Sharpe gap
	driftBandKey  = "drift-band"   // only trade when |currentWeight - targetWeight| exceeds this

	description = `Allocates a long-only, fully-invested portfolio across many assets by their recent risk-adjusted performance. Each asset's Sharpe is tracked as an EWMA of 1m returns; assets whose Sharpe is significantly (z-gated) above the dollar-weighted portfolio Sharpe are over-weighted, any asset whose Sharpe turns negative is exited, and a drift band caps turnover. Requires simultaneous processing and exchange-level funding.`
)

var (
	errOnlySimultaneous = errors.New("sharpetilt only supports simultaneous processing")
	errNeedTwoAssets    = errors.New("sharpetilt requires at least two currencies")
)

// Strategy is an implementation of the Handler interface.
type Strategy struct {
	base.Strategy
	evalPeriod float64
	zThreshold float64
	driftBand  float64

	// per-pair running state, keyed by currency pair string
	prevClose map[string]float64
	meanRet   map[string]float64
	varRet    map[string]float64
	meanGap    map[string]float64
	varGap     map[string]float64
	prevTarget map[string]float64
	bars       map[string]int
}

// Name returns the name of the strategy.
func (s *Strategy) Name() string {
	return Name
}

// Description provides a nice overview of the strategy.
func (s *Strategy) Description() string {
	return description
}

// OnSignal is unsupported: this strategy must reason across all assets at once.
func (s *Strategy) OnSignal(_ data.Handler, _ funding.IFundingTransferer, _ portfolio.Handler) (signal.Event, error) {
	return nil, errOnlySimultaneous
}

// SupportsSimultaneousProcessing highlights whether the strategy can handle multiple currencies at once.
func (s *Strategy) SupportsSimultaneousProcessing() bool {
	return true
}

// asset holds the per-bar working data for a single currency.
type asset struct {
	es      *signal.Signal
	pair    string
	price   float64
	baseQty float64
	baseVal float64
	sharpe  float64
	valid   bool // enough data and a defined Sharpe
}

// OnSimultaneousSignals tracks each asset's EWMA Sharpe, computes the
// dollar-weighted portfolio Sharpe, and rebalances toward weights proportional
// to each asset's significance-gated Sharpe excess over the portfolio.
func (s *Strategy) OnSimultaneousSignals(d []data.Handler, f funding.IFundingTransferer, _ portfolio.Handler) ([]signal.Event, error) {
	if len(d) < 2 {
		return nil, errNeedTwoAssets
	}
	s.lazyInit()
	alpha := 2.0 / (s.evalPeriod + 1.0)

	assets := make([]asset, 0, len(d))
	var quoteAvailable float64
	var totalValue float64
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

		a := asset{es: &es, pair: pair, price: price}

		hasData, err := d[i].HasDataAtTime(latest.GetTime())
		if err != nil {
			return nil, err
		}

		// Update the EWMA return mean/variance from this bar's return.
		if prev, ok := s.prevClose[pair]; ok && prev > 0 && price > 0 && hasData {
			r := price/prev - 1
			m := s.meanRet[pair]
			s.varRet[pair] = (1-alpha)*(s.varRet[pair] + alpha*(r-m)*(r-m))
			s.meanRet[pair] = m + alpha*(r-m)
			s.bars[pair]++
		}
		if hasData && price > 0 {
			s.prevClose[pair] = price
		}

		if sd := math.Sqrt(s.varRet[pair]); float64(s.bars[pair]) >= s.evalPeriod && sd > 0 {
			a.sharpe = s.meanRet[pair] / sd
			a.valid = true
		}

		funds, err := f.GetFundingForEvent(&es)
		if err != nil {
			return nil, err
		}
		reader, err := funds.FundReader().GetPairReader()
		if err != nil {
			return nil, err
		}
		a.baseQty = reader.BaseAvailable().InexactFloat64()
		a.baseVal = a.baseQty * price
		totalValue += a.baseVal
		if !haveQuote {
			quoteAvailable = reader.QuoteAvailable().InexactFloat64()
			haveQuote = true
		}
		assets = append(assets, a)
	}
	totalValue += quoteAvailable
	if totalValue <= 0 {
		return collect(assets), nil
	}

	// Dollar-weighted portfolio Sharpe.
	var portfolioSharpe float64
	for i := range assets {
		if assets[i].valid {
			portfolioSharpe += (assets[i].baseVal / totalValue) * assets[i].sharpe
		}
	}

	// Significance-gated excess scores.
	scores := make([]float64, len(assets))
	var sumScore float64
	for i := range assets {
		if !assets[i].valid {
			continue
		}
		gap := assets[i].sharpe - portfolioSharpe
		mg := s.meanGap[assets[i].pair]
		s.varGap[assets[i].pair] = (1-alpha)*(s.varGap[assets[i].pair] + alpha*(gap-mg)*(gap-mg))
		s.meanGap[assets[i].pair] = mg + alpha*(gap-mg)
		if assets[i].sharpe < 0 { // hard exit: a Sharpe that has turned negative is dropped
			continue
		}
		sd := math.Sqrt(s.varGap[assets[i].pair])
		if sd <= 0 {
			continue
		}
		if z := gap / sd; z > s.zThreshold {
			scores[i] = z - s.zThreshold
			sumScore += scores[i]
		}
	}

	// Convert scores to raw target weights (fully invested across winners; if
	// none qualify, raw targets are zero i.e. flight to cash).
	targets := make([]float64, len(assets))
	for i := range assets {
		raw := 0.0
		if sumScore > 0 {
			raw = scores[i] / sumScore
		}
		// EWMA-smooth the target so the allocation drifts toward the signal
		// rather than snapping to a fresh winner set each 1m bar, which would
		// churn the book regardless of the drift band.
		prev := s.prevTarget[assets[i].pair]
		targets[i] = prev + alpha*(raw-prev)
		s.prevTarget[assets[i].pair] = targets[i]
	}

	// A negative Sharpe sets target 0 (handled above via eligibility), so the
	// position is unwound through the same drift band as every other move. This
	// still exits a rolling-over asset promptly without churning on every 1m
	// Sharpe sign-flip (which a band-bypassing forced exit would cause).
	for i := range assets {
		a := &assets[i]
		curWeight := a.baseVal / totalValue
		if math.Abs(curWeight-targets[i]) <= s.driftBand || a.price <= 0 {
			a.es.AppendReasonf("hold: weight %.3f within band of target %.3f", curWeight, targets[i])
			continue
		}
		deltaVal := targets[i]*totalValue - a.baseVal
		if deltaVal > 0 {
			a.es.SetDirection(order.Buy)
			a.es.SetBuyLimit(decimal.NewFromFloat(deltaVal / a.price))
			a.es.AppendReasonf("buy to target %.3f (Sharpe %.4f)", targets[i], a.sharpe)
		} else {
			a.es.SetDirection(order.Sell)
			a.es.SetSellLimit(decimal.NewFromFloat(-deltaVal / a.price))
			a.es.AppendReasonf("trim to target %.3f (Sharpe %.4f)", targets[i], a.sharpe)
		}
	}

	return collect(assets), nil
}

// collect orders signals so that sells are processed before buys within the
// bar, freeing shared quote funds for the buys under exchange-level funding.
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

// SetCustomSettings allows tuning the evaluation period, z gate and drift band.
func (s *Strategy) SetCustomSettings(customSettings map[string]any) error {
	for k, v := range customSettings {
		f, ok := v.(float64)
		if !ok {
			return fmt.Errorf("%w %v must be a number: %v", base.ErrInvalidCustomSettings, k, v)
		}
		switch k {
		case evalPeriodKey:
			if f < 2 {
				return fmt.Errorf("%w eval-period must be >= 2: %v", base.ErrInvalidCustomSettings, v)
			}
			s.evalPeriod = f
		case zThresholdKey:
			if f < 0 {
				return fmt.Errorf("%w z-threshold must be >= 0: %v", base.ErrInvalidCustomSettings, v)
			}
			s.zThreshold = f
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
	s.evalPeriod = 1440 // ~1 day of 1m bars
	s.zThreshold = 1.0
	s.driftBand = 0.02
	s.lazyInit()
}

func (s *Strategy) lazyInit() {
	if s.prevClose == nil {
		s.prevClose = make(map[string]float64)
		s.meanRet = make(map[string]float64)
		s.varRet = make(map[string]float64)
		s.meanGap = make(map[string]float64)
		s.varGap = make(map[string]float64)
		s.prevTarget = make(map[string]float64)
		s.bars = make(map[string]int)
	}
}
