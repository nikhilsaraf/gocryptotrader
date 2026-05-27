# sharpetilt universe tests (fixed config: RSI/SMA/EMA reversion 3d z2.5, cash, edge4x, hold1d, btcRegime)

## (a) Strategy {BTC + USDT cash} vs 100% BTC

| Window | Strat ret | Sharpe | Sortino | 100% BTC |
|---|---|---|---|---|
| Q4-2024 | +0.23% | 2.22 | 3.17 | +46.25% |
| Q1-2025 | +0.06% | 0.58 | 0.83 | -11.93% |

## (b) Strategy {BTC + SOL + USDT cash} vs 100% BTC vs equal-weight BTC+SOL

| Window | Strat ret | Sharpe | Sortino | 100% BTC | EW BTC+SOL |
|---|---|---|---|---|---|
| Q4-2024 | +0.43% | 0.72 | 1.02 | +46.25% | +35.73% |
| Q1-2025 | +0.55% | 0.71 | 1.02 | -11.93% | -23.03% |

## (c) Does adding assets help? Both start 100% BTC, same config

| Window | 6-asset ret (Sh/So) | BTC+SOL ret (Sh/So) | Δ return |
|---|---|---|---|
| Q4-2024 | +5.50% (6.36/9.21) | +0.43% (0.72/1.02) | +5.07% |
| Q1-2025 | +0.10% (0.10/0.15) | +0.55% (0.71/1.02) | -0.45% |
