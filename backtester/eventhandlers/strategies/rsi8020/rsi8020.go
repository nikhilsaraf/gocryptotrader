package rsi8020

import (
	"fmt"
	"time"

	"github.com/shopspring/decimal"
	"github.com/thrasher-corp/gct-ta/indicators"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

const (
	// Name is the strategy name
	Name          = "rsi8020"
	rsiPeriodKey  = "rsi-period"
	rsiLowKey     = "rsi-low"
	rsiHighKey    = "rsi-high"
	targetHighKey  = "target-allocation-high"
	targetLowKey   = "target-allocation-low"
	trendSMAKey    = "trend-sma-period"
	trendBandKey   = "trend-band"
	defaultSMA     = 200  // default SMA trend-filter lookback
	defaultBand    = 0.05 // default deadband around the SMA
	description    = `RSI strategy that rebalances a single spot pair to a target base-currency allocation: when RSI is oversold it tops the base holding up to the high target (default 80%), and when RSI is overbought it trims the base holding down to the low target (default 20%).`
)

// Strategy is an implementation of the Handler interface
type Strategy struct {
	base.Strategy
	rsiPeriod  decimal.Decimal
	rsiLow     decimal.Decimal
	rsiHigh    decimal.Decimal
	targetHigh decimal.Decimal // base allocation fraction to reach when buying (RSI oversold)
	targetLow  decimal.Decimal // base allocation fraction to reach when selling (RSI overbought)
	trendSMA   int             // SMA trend-filter lookback in candles
	trendBand  float64         // deadband fraction around the SMA
}

// Name returns the name of the strategy
func (s *Strategy) Name() string {
	return Name
}

// Description provides a nice overview of the strategy
func (s *Strategy) Description() string {
	return description
}

// OnSignal handles a data event and returns the action the strategy believes
// should occur. It emits a buy when RSI is at or below the low threshold and a
// sell when RSI is at or above the high threshold, sizing each order so the base
// currency reaches its target portfolio allocation.
func (s *Strategy) OnSignal(d data.Handler, f funding.IFundingTransferer, _ portfolio.Handler) (signal.Event, error) {
	if d == nil {
		return nil, common.ErrNilEvent
	}
	es, err := s.GetBaseData(d)
	if err != nil {
		return nil, err
	}

	latest, err := d.Latest()
	if err != nil {
		return nil, err
	}
	es.SetPrice(latest.GetClosePrice())

	if offset := latest.GetOffset(); offset <= s.rsiPeriod.IntPart() {
		es.AppendReason("Not enough data for signal generation")
		es.SetDirection(order.DoNothing)
		return &es, nil
	}

	dataRange, err := d.StreamClose()
	if err != nil {
		return nil, err
	}
	backfilledData, err := s.backfillMissingData(dataRange, es.GetTime())
	if err != nil {
		return nil, err
	}
	rsi := indicators.RSI(backfilledData, int(s.rsiPeriod.IntPart()))
	latestRSIValue := decimal.NewFromFloat(rsi[len(rsi)-1])

	hasDataAtTime, err := d.HasDataAtTime(latest.GetTime())
	if err != nil {
		return nil, err
	}
	if !hasDataAtTime {
		es.SetDirection(order.MissingData)
		es.AppendReasonf("missing data at %v, cannot perform any actions. RSI %v", latest.GetTime(), latestRSIValue)
		return &es, nil
	}

	trend := smaTrend(backfilledData, s.trendSMA, s.trendBand)
	switch {
	case latestRSIValue.GreaterThanOrEqual(s.rsiHigh):
		if trend >= 0 {
			es.SetDirection(order.DoNothing)
			es.AppendReason("overbought but not in a downtrend, holding")
			break
		}
		es.SetDirection(order.Sell)
		if err := s.setRebalanceLimit(&es, f, s.targetLow); err != nil {
			return nil, err
		}
	case latestRSIValue.LessThanOrEqual(s.rsiLow):
		if trend < 0 {
			es.SetDirection(order.DoNothing)
			es.AppendReason("oversold but in a confirmed downtrend, not catching the knife")
			break
		}
		es.SetDirection(order.Buy)
		if err := s.setRebalanceLimit(&es, f, s.targetHigh); err != nil {
			return nil, err
		}
	default:
		// Neutral RSI: hold. Deploying at confirmed-uptrend prices proved worse
		// than waiting for an RSI-oversold dip within the uptrend, which buys
		// the same exposure at a materially better price.
		es.SetDirection(order.DoNothing)
	}
	es.AppendReasonf("RSI at %v", latestRSIValue)

	return &es, nil
}

// setRebalanceLimit sizes the order so the base currency moves to targetFraction
// of the total portfolio value. The delta is expressed as a base-currency limit
// (BuyLimit for buys, SellLimit for sells) which the size manager honours as an
// upper bound for the order. A DoNothing direction is set when no trade is needed
// to reach the target (e.g. already overweight on a buy signal).
func (s *Strategy) setRebalanceLimit(es *signal.Signal, f funding.IFundingTransferer, targetFraction decimal.Decimal) error {
	if f == nil {
		return fmt.Errorf("%w funding transferer", gctcommon.ErrNilPointer)
	}
	pair, err := f.GetFundingForEvent(es)
	if err != nil {
		return err
	}
	reader, err := pair.FundReader().GetPairReader()
	if err != nil {
		return err
	}

	price := es.GetClosePrice()
	if price.LessThanOrEqual(decimal.Zero) {
		es.SetDirection(order.DoNothing)
		es.AppendReason("no price available to rebalance")
		return nil
	}

	baseHeld := reader.BaseAvailable()
	quoteHeld := reader.QuoteAvailable()
	baseValue := baseHeld.Mul(price)
	totalValue := baseValue.Add(quoteHeld)
	targetBaseValue := totalValue.Mul(targetFraction)
	deltaValue := targetBaseValue.Sub(baseValue) // positive => need to buy, negative => need to sell
	deltaBase := deltaValue.Div(price).Abs()

	switch es.GetDirection() {
	case order.Buy:
		if deltaValue.LessThanOrEqual(decimal.Zero) {
			es.SetDirection(order.DoNothing)
			es.AppendReasonf("already at or above %s base allocation, no buy required", targetFraction.Mul(decimal.NewFromInt(100)))
			return nil
		}
		es.SetBuyLimit(deltaBase)
	case order.Sell:
		if deltaValue.GreaterThanOrEqual(decimal.Zero) {
			es.SetDirection(order.DoNothing)
			es.AppendReasonf("already at or below %s base allocation, no sell required", targetFraction.Mul(decimal.NewFromInt(100)))
			return nil
		}
		es.SetSellLimit(deltaBase)
	}
	return nil
}

// SupportsSimultaneousProcessing highlights whether the strategy can handle
// multiple currency calculations at once
func (s *Strategy) SupportsSimultaneousProcessing() bool {
	return true
}

// OnSimultaneousSignals analyses multiple data points simultaneously
func (s *Strategy) OnSimultaneousSignals(d []data.Handler, f funding.IFundingTransferer, _ portfolio.Handler) ([]signal.Event, error) {
	var resp []signal.Event
	var errs error
	for i := range d {
		latest, err := d[i].Latest()
		if err != nil {
			return nil, err
		}
		sigEvent, err := s.OnSignal(d[i], f, nil)
		if err != nil {
			errs = gctcommon.AppendError(errs, fmt.Errorf("%v %v %v %w",
				latest.GetExchange(),
				latest.GetAssetType(),
				latest.Pair(),
				err))
		} else {
			resp = append(resp, sigEvent)
		}
	}
	return resp, errs
}

// SetCustomSettings allows a user to modify the RSI limits and allocation targets in their config
func (s *Strategy) SetCustomSettings(customSettings map[string]any) error {
	for k, v := range customSettings {
		switch k {
		case rsiHighKey:
			rsiHigh, ok := v.(float64)
			if !ok || rsiHigh <= 0 {
				return fmt.Errorf("%w provided rsi-high value could not be parsed: %v", base.ErrInvalidCustomSettings, v)
			}
			s.rsiHigh = decimal.NewFromFloat(rsiHigh)
		case rsiLowKey:
			rsiLow, ok := v.(float64)
			if !ok || rsiLow <= 0 {
				return fmt.Errorf("%w provided rsi-low value could not be parsed: %v", base.ErrInvalidCustomSettings, v)
			}
			s.rsiLow = decimal.NewFromFloat(rsiLow)
		case rsiPeriodKey:
			rsiPeriod, ok := v.(float64)
			if !ok || rsiPeriod <= 0 {
				return fmt.Errorf("%w provided rsi-period value could not be parsed: %v", base.ErrInvalidCustomSettings, v)
			}
			s.rsiPeriod = decimal.NewFromFloat(rsiPeriod)
		case targetHighKey:
			target, ok := v.(float64)
			if !ok || target <= 0 || target > 1 {
				return fmt.Errorf("%w provided target-allocation-high value must be in (0,1]: %v", base.ErrInvalidCustomSettings, v)
			}
			s.targetHigh = decimal.NewFromFloat(target)
		case targetLowKey:
			target, ok := v.(float64)
			if !ok || target < 0 || target > 1 {
				return fmt.Errorf("%w provided target-allocation-low value must be in [0,1]: %v", base.ErrInvalidCustomSettings, v)
			}
			s.targetLow = decimal.NewFromFloat(target)
		case trendSMAKey:
			sma, ok := v.(float64)
			if !ok || sma < 1 {
				return fmt.Errorf("%w provided trend-sma-period value must be >= 1: %v", base.ErrInvalidCustomSettings, v)
			}
			s.trendSMA = int(sma)
		case trendBandKey:
			band, ok := v.(float64)
			if !ok || band < 0 {
				return fmt.Errorf("%w provided trend-band value must be >= 0: %v", base.ErrInvalidCustomSettings, v)
			}
			s.trendBand = band
		default:
			return fmt.Errorf("%w unrecognised custom setting key %v with value %v. Cannot apply", base.ErrInvalidCustomSettings, k, v)
		}
	}

	return nil
}

// SetDefaults sets the custom settings to their default values
func (s *Strategy) SetDefaults() {
	s.rsiHigh = decimal.NewFromInt(70)
	s.rsiLow = decimal.NewFromInt(30)
	s.rsiPeriod = decimal.NewFromInt(14)
	s.targetHigh = decimal.NewFromFloat(0.8)
	s.targetLow = decimal.NewFromFloat(0.2)
	s.trendSMA = defaultSMA
	s.trendBand = defaultBand
}

// smaTrend classifies the latest close relative to the simple moving average of
// the last period closes, using a deadband to avoid whipsawing on crossings:
// +1 when decisively above (uptrend), -1 when decisively below (downtrend), and
// 0 within the band or before enough data exists to form the average.
func smaTrend(closes []float64, period int, band float64) int {
	if len(closes) < period {
		return 0
	}
	var sum float64
	for _, c := range closes[len(closes)-period:] {
		sum += c
	}
	sma := sum / float64(period)
	price := closes[len(closes)-1]
	switch {
	case price > sma*(1+band):
		return 1
	case price < sma*(1-band):
		return -1
	default:
		return 0
	}
}

// backfillMissingData replaces missing data with the previous candle's data so RSI
// can be calculated correctly. The decision to handle missing data occurs at the
// strategy level as not all strategies may wish to modify data.
func (s *Strategy) backfillMissingData(d []decimal.Decimal, t time.Time) ([]float64, error) {
	resp := make([]float64, len(d))
	var missingDataStreak int64
	for i := range d {
		if d[i].IsZero() && i > int(s.rsiPeriod.IntPart()) {
			d[i] = d[i-1]
			missingDataStreak++
		} else {
			missingDataStreak = 0
		}
		if missingDataStreak >= s.rsiPeriod.IntPart() {
			return nil, fmt.Errorf("missing data exceeds RSI period length of %v at %s and will distort results. %w",
				s.rsiPeriod,
				t.Format(time.DateTime),
				base.ErrTooMuchBadData)
		}
		resp[i] = d[i].InexactFloat64()
	}
	return resp, nil
}
