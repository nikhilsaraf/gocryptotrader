# sharpetilt combine stage — scoring window 2025-04-01..06-30 (1m, full 3 months)

Combinations evaluated: **3744** · runtime **2m33.368s** · cores 1.
Benchmarks: BTC +31.15%, equal-weight +10.71%. Ranked by equity Sharpe (Sortino shown too).

## Top 10

| # | Sharpe | Sortino | Return | Config |
|---|---|---|---|---|
| 1 | 3.19 | 4.52 | +8.61% | [2band] sma/mom/4320m/z2.5@50% + sma/rev/4320m/z2.5@50% edge8x |
| 2 | 3.09 | 4.38 | +9.33% | [3band] sma/mom/4320m/z2.5@50% + sma/rev/4320m/z2.5@25% + ema/rev/4320m/z2.0@25% edge8x |
| 3 | 2.94 | 4.17 | +8.39% | [2band] sma/mom/4320m/z2.5@50% + sma/rev/4320m/z2.5@50% edge4x |
| 4 | 2.94 | 4.24 | +8.69% | [2band] sma/mom/4320m/z2.5@30% + sma/rev/4320m/z2.5@70% edge8x |
| 5 | 2.90 | 4.11 | +9.50% | [3band] sma/mom/4320m/z2.5@50% + sma/rev/4320m/z2.5@25% + ema/rev/4320m/z2.0@25% edge4x |
| 6 | 2.81 | 4.05 | +8.83% | [2band] sma/mom/4320m/z2.5@30% + sma/rev/4320m/z2.5@70% edge4x |
| 7 | 2.77 | 3.96 | +13.09% | [2band] sma/mom/4320m/z2.5@30% + ema/rev/4320m/z2.0@70% edge1x |
| 8 | 2.72 | 3.85 | +9.30% | [3band] rsi/rev/4320m/z2.5@25% + sma/mom/4320m/z2.5@50% + sma/rev/4320m/z2.5@25% edge4x |
| 9 | 2.71 | 3.92 | +9.05% | [3band] sma/mom/4320m/z2.5@25% + sma/rev/4320m/z2.5@50% + ema/rev/4320m/z2.0@25% edge8x |
| 10 | 2.70 | 3.81 | +9.24% | [2band] sma/mom/4320m/z2.5@50% + ema/rev/4320m/z2.0@50% edge8x |

## Bottom 10

| # | Sharpe | Sortino | Return | Config |
|---|---|---|---|---|
| 1 | -1.23 | -1.73 | -19.66% | [1band] sma p=1440m z0.5 edge4x |
| 2 | -1.23 | -1.73 | -19.68% | [1band] sma p=1440m z0.5 edge1x |
| 3 | -1.21 | -1.70 | -19.42% | [1band] sma p=1440m z0.5 edge2x |
| 4 | -1.19 | -1.66 | -19.04% | [1band] sma p=1440m z0.5 edge8x |
| 5 | -1.18 | -1.65 | -18.83% | [1band] sma p=1440m z0.5 edge2x/exΘ |
| 6 | -1.16 | -1.63 | -18.61% | [1band] sma p=1440m z0.5 edge4x/exΘ |
| 7 | -1.15 | -1.61 | -18.48% | [1band] sma p=1440m z0.5 edge1x/exΘ |
| 8 | -1.14 | -1.60 | -18.25% | [1band] sma p=1440m z0.5 edge8x/exΘ |
| 9 | -1.02 | -1.44 | -17.20% | [1band] ema p=1440m z0.5 edge1x |
| 10 | -1.01 | -1.41 | -16.98% | [1band] ema p=1440m z0.5 edge4x |
