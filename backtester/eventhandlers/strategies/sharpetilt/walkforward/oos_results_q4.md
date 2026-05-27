# sharpetilt OUT-OF-SAMPLE validation — q4 (2024-10-01..2024-12-31), disjoint from the in-sample window (1m)

Combinations evaluated: **16512** · runtime **2m26.055s** · cores 12.
Benchmarks: BTC +46.10%, equal-weight +122.63%. Ranked by equity Sharpe (Sortino shown too).

## Top 25

| # | Sharpe | Sortino | Return | Config |
|---|---|---|---|---|
| 1 | 6.63 | 9.52 | +308.21% | [3band] rsi/mom/1440m/z1.0@40% + sma/mom/1440m/z1.0@40% + ema/mom/1440m/z1.0@20% edge8x/hold1d |
| 2 | 6.61 | 9.50 | +270.74% | [3band] sortino/1440m/z1.0@25% + sma/mom/1440m/z1.0@50% + ema/mom/1440m/z1.0@25% edge8x/hold1d |
| 3 | 6.58 | 9.33 | +19.94% | [3band] sharpe/1440m/z1.0@20% + rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 4 | 6.57 | 9.35 | +19.37% | [3band] sma/mom/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 5 | 6.49 | 9.43 | +8.67% | [2band] rsi/rev/4320m/z2.5@30% + sma/rev/4320m/z2.5@70% edge1x/cash/hold1d/btcRegime |
| 6 | 6.49 | 9.33 | +310.60% | [2band] sma/mom/1440m/z1.0@30% + ema/mom/1440m/z1.0@70% edge4x/hold1d |
| 7 | 6.48 | 9.22 | +18.35% | [3band] rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@40% + ema/mom/1440m/z1.0@20% edge8x/cash/hold1d/btcRegime |
| 8 | 6.46 | 9.17 | +19.72% | [3band] sortino/1440m/z1.0@20% + rsi/rev/4320m/z2.5@40% + sma/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 9 | 6.41 | 9.07 | +18.52% | [3band] sharpe/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 10 | 6.38 | 9.05 | +17.48% | [3band] sortino/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge8x/cash/hold1d/btcRegime |
| 11 | 6.36 | 9.17 | +280.13% | [3band] sharpe/1440m/z1.0@25% + sma/mom/1440m/z1.0@25% + ema/mom/1440m/z1.0@50% edge8x/hold1d |
| 12 | 6.32 | 8.94 | +21.91% | [3band] sharpe/1440m/z1.0@25% + rsi/rev/4320m/z2.5@25% + sma/rev/4320m/z2.5@50% edge8x/cash/hold1d/btcRegime |
| 13 | 6.29 | 9.12 | +7.90% | [3band] rsi/rev/4320m/z2.5@25% + sma/rev/4320m/z2.5@50% + ema/rev/4320m/z2.5@25% edge1x/cash/hold1d/btcRegime |
| 14 | 6.29 | 8.88 | +18.52% | [3band] sortino/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge4x/cash/hold1d/btcRegime |
| 15 | 6.27 | 9.00 | +265.87% | [3band] sharpe/1440m/z1.0@34% + sma/mom/1440m/z1.0@33% + ema/mom/1440m/z1.0@33% edge8x/hold1d |
| 16 | 6.27 | 8.91 | +18.77% | [3band] sma/mom/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge4x/cash/btcRegime |
| 17 | 6.25 | 8.88 | +17.18% | [3band] sma/mom/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge8x/cash/hold1d/btcRegime |
| 18 | 6.22 | 8.83 | +21.89% | [3band] sma/mom/1440m/z1.0@25% + sma/rev/4320m/z2.5@50% + ema/rev/4320m/z2.5@25% edge8x/cash/hold1d/btcRegime |
| 19 | 6.20 | 8.80 | +16.72% | [3band] sharpe/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge8x/cash/hold1d/btcRegime |
| 20 | 6.16 | 8.82 | +264.06% | [3band] rsi/mom/1440m/z1.0@25% + sma/mom/1440m/z1.0@25% + ema/mom/1440m/z1.0@50% edge8x/hold1d |
| 21 | 6.15 | 8.84 | +141.55% | [2band] sma/mom/1440m/z1.0@40% + ema/mom/1440m/z1.0@60% edge1x/hold1d/btcRegime |
| 22 | 6.14 | 8.72 | +21.08% | [3band] sma/mom/1440m/z1.0@25% + sma/rev/4320m/z2.5@25% + ema/rev/4320m/z2.5@50% edge8x/cash/hold1d/btcRegime |
| 23 | 6.14 | 8.71 | +19.75% | [3band] sma/mom/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge2x/cash/btcRegime |
| 24 | 6.13 | 8.69 | +20.55% | [3band] sma/mom/1440m/z1.0@20% + sma/rev/4320m/z2.5@40% + ema/rev/4320m/z2.5@40% edge1x/cash/btcRegime |
| 25 | 6.11 | 8.74 | +257.12% | [2band] sortino/1440m/z1.0@30% + sma/mom/1440m/z1.0@70% edge8x/hold1d |
