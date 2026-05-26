package rsi8020

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
)

func TestName(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	assert.Equal(t, Name, s.Name(), "Name should return the strategy name")
}

func TestSupportsSimultaneousProcessing(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	assert.True(t, s.SupportsSimultaneousProcessing(), "SupportsSimultaneousProcessing should return true")
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	s.SetDefaults()
	assert.True(t, s.rsiHigh.Equal(decimal.NewFromInt(70)), "rsiHigh should default to 70")
	assert.True(t, s.rsiLow.Equal(decimal.NewFromInt(30)), "rsiLow should default to 30")
	assert.True(t, s.rsiPeriod.Equal(decimal.NewFromInt(14)), "rsiPeriod should default to 14")
	assert.True(t, s.targetHigh.Equal(decimal.NewFromFloat(0.8)), "targetHigh should default to 0.8")
	assert.True(t, s.targetLow.Equal(decimal.NewFromFloat(0.2)), "targetLow should default to 0.2")
}

func TestSetCustomSettings(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	require.NoError(t, s.SetCustomSettings(nil), "SetCustomSettings must not error on nil")

	valid := map[string]any{
		rsiPeriodKey:  float64(14),
		rsiLowKey:     float64(30),
		rsiHighKey:    float64(70),
		targetHighKey: 0.8,
		targetLowKey:  0.2,
	}
	require.NoError(t, s.SetCustomSettings(valid), "SetCustomSettings must not error on valid input")
	assert.True(t, s.targetHigh.Equal(decimal.NewFromFloat(0.8)), "targetHigh should be applied")
	assert.True(t, s.targetLow.Equal(decimal.NewFromFloat(0.2)), "targetLow should be applied")

	for _, tc := range []struct {
		name string
		key  string
		val  any
	}{
		{"non-float rsi-period", rsiPeriodKey, "14"},
		{"target-high above one", targetHighKey, 1.5},
		{"target-high zero", targetHighKey, float64(0)},
		{"target-low negative", targetLowKey, -0.1},
		{"unknown key", "nonsense", float64(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := (&Strategy{}).SetCustomSettings(map[string]any{tc.key: tc.val})
			assert.ErrorIs(t, err, base.ErrInvalidCustomSettings, "should return ErrInvalidCustomSettings")
		})
	}
}
