#!/bin/bash
# Usage: gen_config.sh <outfile> <interval_ns> <start> <end> <eval> <z> <band> <base1> [base2 ...]
out="$1"; interval="$2"; start="$3"; end="$4"; eval="$5"; z="$6"; band="$7"; shift 7
bases="$*"

cs=""
first=1
for b in $bases; do
  [ $first -eq 0 ] && cs="$cs,"
  first=0
  cs="$cs
  {
   \"exchange-name\": \"binance\",
   \"asset\": \"spot\",
   \"base\": \"$b\",
   \"quote\": \"USDT\",
   \"buy-side\":  { \"minimum-size\": \"0.00000001\", \"maximum-size\": \"0\", \"maximum-total\": \"0\" },
   \"sell-side\": { \"minimum-size\": \"0.00000001\", \"maximum-size\": \"0\", \"maximum-total\": \"0\" },
   \"min-slippage-percent\": \"0\",
   \"max-slippage-percent\": \"0\",
   \"maker-fee-override\": \"0.001\",
   \"taker-fee-override\": \"0.001\",
   \"maximum-holdings-ratio\": \"0\",
   \"skip-candle-volume-fitting\": true,
   \"use-exchange-order-limits\": false,
   \"use-exchange-pnl-calculation\": false
  }"
done

cat > "$out" <<EOF
{
 "nickname": "sharpetilt-run",
 "goal": "sharpe-tilt multi-asset allocation",
 "strategy-settings": {
  "name": "sharpetilt",
  "use-simultaneous-signal-processing": true,
  "disable-usd-tracking": true,
  "custom-settings": { "eval-period": $eval, "z-threshold": $z, "drift-band": $band }
 },
 "funding-settings": {
  "use-exchange-level-funding": true,
  "exchange-level-funding": [
   { "exchange-name": "binance", "asset": "spot", "currency": "USDT", "initial-funds": "10000", "transfer-fee": "0" }
  ]
 },
 "currency-settings": [$cs
 ],
 "data-settings": {
  "interval": $interval,
  "data-type": "candle",
  "verbose-exchange-requests": false,
  "api-data": { "start-date": "$start", "end-date": "$end", "inclusive-end-date": false }
 },
 "portfolio-settings": {
  "leverage": { "can-use-leverage": false, "maximum-orders-with-leverage-ratio": "0", "maximum-leverage-rate": "0", "maximum-collateral-leverage-rate": "0" },
  "buy-side":  { "minimum-size": "0.00000001", "maximum-size": "0", "maximum-total": "0" },
  "sell-side": { "minimum-size": "0.00000001", "maximum-size": "0", "maximum-total": "0" }
 },
 "statistic-settings": { "risk-free-rate": "0" }
}
EOF
echo "wrote $out with $(echo $bases | wc -w) pairs"
