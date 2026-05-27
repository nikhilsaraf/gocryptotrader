# sharpetilt OUT-OF-SAMPLE validation — Q1 2025 (2025-01-01..03-31), disjoint from the in-sample window (1m)

Combinations evaluated: **16512** · runtime **2m18.176s** · cores 12.
Benchmarks: BTC -12.08%, equal-weight -32.09%. Ranked by equity Sharpe (Sortino shown too).

## Top 25

| # | Sharpe | Sortino | Return | Config |
|---|---|---|---|---|
| 1 | 1.63 | 2.38 | +3.05% | [2band] rsi/rev/4320m/z2.5@70% + ema/rev/4320m/z2.5@30% edge8x/cash/hold1d/btcRegime |
| 2 | 1.57 | 2.27 | +1.93% | [2band] rsi/rev/4320m/z2.5@30% + ema/rev/4320m/z2.5@70% edge2x/cash/hold1d/btcRegime |
| 3 | 1.50 | 2.18 | +2.91% | [2band] rsi/rev/4320m/z2.5@70% + sma/rev/4320m/z2.5@30% edge8x/cash/hold1d/btcRegime |
| 4 | 1.49 | 2.18 | +2.55% | [2band] rsi/rev/4320m/z2.5@60% + sma/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 5 | 1.44 | 2.09 | +2.30% | [3band] rsi/rev/4320m/z2.5@50% + sma/rev/4320m/z2.5@25% + ema/rev/4320m/z2.5@25% edge4x/cash/hold1d/btcRegime |
| 6 | 1.37 | 1.99 | +2.10% | [3band] rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@20% edge2x/cash/hold1d/btcRegime |
| 7 | 1.30 | 1.88 | +1.90% | [3band] rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@20% edge4x/cash/hold1d/btcRegime |
| 8 | 1.30 | 1.88 | +1.97% | [2band] rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@60% edge4x/cash/hold1d/btcRegime |
| 9 | 1.25 | 1.81 | +1.88% | [2band] rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@60% edge2x/cash/hold1d/btcRegime |
| 10 | 1.23 | 1.78 | +1.69% | [3band] rsi/rev/4320m/z2.5@34% + sma/rev/4320m/z2.5@33% + ema/rev/4320m/z2.5@33% edge2x/cash/hold1d/btcRegime |
| 11 | 1.22 | 1.73 | +6.82% | [2band] sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@60% edge2x/cash/hold1d |
| 12 | 1.16 | 1.68 | +1.82% | [2band] rsi/rev/4320m/z2.5@50% + sma/rev/4320m/z2.5@50% edge4x/cash/hold1d/btcRegime |
| 13 | 1.14 | 1.65 | +1.52% | [2band] rsi/rev/4320m/z2.5@30% + ema/rev/4320m/z2.5@70% edge1x/cash/hold1d/btcRegime |
| 14 | 1.12 | 1.62 | +2.08% | [2band] rsi/rev/4320m/z2.5@70% + ema/rev/4320m/z2.5@30% edge4x/cash/hold1d/btcRegime |
| 15 | 1.07 | 1.51 | +6.19% | [2band] sma/rev/4320m/z2.5@30% + ema/rev/4320m/z2.5@70% edge2x/cash/hold1d |
| 16 | 1.04 | 1.50 | +1.48% | [2band] rsi/rev/4320m/z2.5@30% + sma/rev/4320m/z2.5@70% edge2x/cash/hold1d/btcRegime |
| 17 | 0.97 | 1.40 | +1.34% | [3band] rsi/rev/4320m/z2.5@34% + sma/rev/4320m/z2.5@33% + ema/rev/4320m/z2.5@33% edge1x/cash/hold1d/btcRegime |
| 18 | 0.95 | 1.34 | +5.19% | [2band] sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@60% edge4x/cash/hold1d |
| 19 | 0.94 | 1.35 | +3.22% | [2band] rsi/rev/4320m/z2.5@50% + ema/mom/4320m/z2.5@50% edge8x/cash/btcRegime |
| 20 | 0.93 | 1.35 | +1.32% | [2band] rsi/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@60% edge2x/cash/hold1d/btcRegime |
| 21 | 0.93 | 1.30 | +5.11% | [2band] sma/rev/4320m/z2.5@30% + ema/rev/4320m/z2.5@70% edge4x/cash/hold1d |
| 22 | 0.92 | 1.30 | +5.11% | [2band] rsi/rev/4320m/z2.5@30% + sma/mom/4320m/z2.5@70% edge8x/cash |
| 23 | 0.90 | 1.27 | +4.77% | [2band] sma/rev/4320m/z2.5@30% + ema/rev/4320m/z2.5@70% edge8x/cash/hold1d |
| 24 | 0.86 | 1.24 | +1.14% | [3band] rsi/rev/4320m/z2.5@25% + sma/rev/4320m/z2.5@50% + ema/rev/4320m/z2.5@25% edge1x/cash/hold1d/btcRegime |
| 25 | 0.85 | 1.22 | +3.11% | [2band] rsi/rev/4320m/z2.5@40% + ema/mom/4320m/z2.5@60% edge8x/cash/btcRegime |
