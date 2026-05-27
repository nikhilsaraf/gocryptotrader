### (A) Legacy reproduction — single band, excludeNegative=true (must match prior run)

| Fold | Test | Chosen | TestRet | BTC | EqualWt |
|---|---|---|---|---|---|
| F1 | 04-29..05-12 | eval=1440/z=0.5 | +15.69% | +9.52% | +18.02% |
| F2 | 05-13..05-26 | eval=1440/z=1 | +3.01% | +5.93% | -0.41% |
| F3 | 05-27..06-09 | eval=1440/z=1.5 | -4.63% | -3.45% | -8.78% |
| F4 | 06-10..06-23 | eval=1440/z=2.5 | -1.98% | -8.55% | -19.40% |
| F5 | 06-24..06-30 | eval=1440/z=2.5 | +0.30% | +2.78% | +2.82% |

**Legacy chained OOS: strategy +11.75% · BTC +5.28% · equal-weight -11.14%** (prior: +11.75 / +5.28 / -11.14)

### (B) New multi-timeframe ensemble — excludeNegative=false

- short  eval=15m  z>=2.0  alloc=20%
- medium eval=60m  z>=1.5  alloc=30%
- long   eval=240m  z>=1.0  alloc=50%

| Period | Strategy | BTC (hold) | EqualWt (hold) |
|---|---|---|---|
| Apr 01-15 | -8.87% | +2.64% | -2.78% |
| Apr 15-30 | -4.18% | +11.31% | +10.73% |
| May 01-15 | +8.77% | +9.94% | +21.70% |
| May 15-31 | -11.17% | +0.57% | -9.86% |
| Jun 01-15 | -9.93% | +0.74% | -5.49% |
| Jun 16-30 | -7.09% | +2.63% | -0.75% |

**New full 3 months — strategy -30.75% (Sharpe -3.26, final $6851) · BTC +31.23% · equal-weight +10.79%**
