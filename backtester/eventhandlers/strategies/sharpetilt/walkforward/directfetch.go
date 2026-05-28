// directfetch is a faster path than fetchConfig for the multi-year longrun
// cache extension: it hits Binance's public klines endpoint in parallel
// (bounded concurrency) and inserts straight into the shared sqlite cache,
// per-pair gap-analyzed against what's already cached so nothing is re-fetched.
// The engine-based path goes through gocryptotrader's exchange rate-limiter
// which pacing-throttles 1m kline fetches well below Binance's IP-level cap.
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/uuid"
	"github.com/thrasher-corp/gocryptotrader/database"
	dbcandle "github.com/thrasher-corp/gocryptotrader/database/repository/candle"
	dbexchange "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
)

const (
	binanceKlines    = "https://api.binance.com/api/v3/klines"
	klineMaxLimit    = 1000
	fetchConcurrency = 21 // one goroutine per pair; aggregate kept under Binance's 6000-weight/min IP cap by HTTP RTT
	insertBatchSize  = 100_000
)

// binanceClient forces HTTP/1.1 so each concurrent fetcher gets its own TCP
// connection (Binance's HTTP/2 server caps concurrent streams per connection,
// bottlenecking multiplexed requests over a single TCP socket).
var binanceClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		MaxConnsPerHost:     100,
		IdleConnTimeout:     90 * time.Second,
	},
}

// directFetchAll fetches 1m candles for each base/USDT pair over [start, end)
// from Binance directly. Per-pair gap analysis runs sequentially upfront;
// HTTP fetches run with bounded concurrency; a single writer goroutine
// drains a buffered queue of batched candle items into sqlite so concurrent
// fetchers never block on each other's inserts (sqlite serializes writes).
func directFetchAll(bases []string, start, end time.Time) error {
	if _, err := dbexchange.UUIDByName(exchangeName); err != nil {
		if ierr := dbexchange.Insert(dbexchange.Details{Name: exchangeName}); ierr != nil {
			return fmt.Errorf("seed exchange: %w", ierr)
		}
	}
	uid, err := dbexchange.UUIDByName(exchangeName)
	if err != nil {
		return err
	}
	type pairJob struct {
		base   string
		ranges []fetchRange
	}
	var jobs []pairJob
	for _, b := range bases {
		ranges := planMissingRanges(b, start, end)
		if len(ranges) == 0 {
			fmt.Fprintf(os.Stderr, "skip %sUSDT (already cached over the full range)\n", b)
			continue
		}
		var total time.Duration
		for _, r := range ranges {
			total += r.end.Sub(r.start)
		}
		fmt.Fprintf(os.Stderr, "plan %sUSDT: %d range(s), ~%d candles\n", b, len(ranges), int(total.Minutes()))
		jobs = append(jobs, pairJob{b, ranges})
	}
	fmt.Fprintf(os.Stderr, "fetching %d pairs (concurrency %d)...\n", len(jobs), fetchConcurrency)

	// Speed up sqlite writes: WAL mode allows concurrent reads while writing,
	// NORMAL sync skips per-commit fsync (data survives process crashes but
	// not OS crashes — fine for a re-runnable fetch), large cache reduces
	// disk I/O. These persist for this process's connection only.
	if _, perr := database.DB.SQL.Exec("PRAGMA journal_mode=WAL"); perr != nil {
		fmt.Fprintf(os.Stderr, "warn: PRAGMA journal_mode=WAL failed: %v\n", perr)
	}
	if _, perr := database.DB.SQL.Exec("PRAGMA synchronous=NORMAL"); perr != nil {
		fmt.Fprintf(os.Stderr, "warn: PRAGMA synchronous=NORMAL failed: %v\n", perr)
	}
	if _, perr := database.DB.SQL.Exec("PRAGMA cache_size=-200000"); perr != nil { // 200MB cache
		fmt.Fprintf(os.Stderr, "warn: PRAGMA cache_size failed: %v\n", perr)
	}
	if _, perr := database.DB.SQL.Exec("PRAGMA temp_store=MEMORY"); perr != nil {
		fmt.Fprintf(os.Stderr, "warn: PRAGMA temp_store failed: %v\n", perr)
	}
	// Bound WAL growth: without periodic checkpoints WAL hits multi-GB and
	// each new insert pays an O(WAL) overhead, slowing writer monotonically.
	// 10000 pages ~= 40MB triggers an auto-checkpoint per insert (cheap when
	// the WAL is small) so the WAL stays bounded.
	if _, perr := database.DB.SQL.Exec("PRAGMA wal_autocheckpoint=10000"); perr != nil {
		fmt.Fprintf(os.Stderr, "warn: PRAGMA wal_autocheckpoint failed: %v\n", perr)
	}

	// Single writer drains the queue serially so HTTP fetchers don't pile up
	// on the sqlite write lock. Queue capacity = 3x fetchConcurrency so each
	// fetcher can park multiple batches and keep fetching, smoothing the
	// burstiness of HTTP arrival vs serial insert.
	writeQueue := make(chan *dbcandle.Item, fetchConcurrency*3)
	writerDone := make(chan error, 1)
	var writtenRows atomic.Int64
	var insertCount atomic.Int64
	go func() {
		for item := range writeQueue {
			n := len(item.Candles)
			t0 := time.Now()
			if ierr := bulkInsertCandles(item); ierr != nil {
				writerDone <- fmt.Errorf("%s%s insert: %w", item.Base, item.Quote, ierr)
				// drain remaining items so fetchers don't block forever
				for range writeQueue {
				}
				return
			}
			elapsed := time.Since(t0)
			ic := insertCount.Add(1)
			if ic%10 == 0 {
				fmt.Fprintf(os.Stderr, "writer: %d inserts done, last %d rows in %s (queue=%d)\n",
					ic, n, elapsed.Round(time.Millisecond), len(writeQueue))
			}
			writtenRows.Add(int64(n))
			// Periodic TRUNCATE checkpoint resets WAL to zero size, keeping
			// subsequent inserts fast (vs the monotonic slowdown we hit when
			// WAL grew to multi-GB without checkpointing).
			if ic%25 == 0 {
				cpStart := time.Now()
				if _, perr := database.DB.SQL.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); perr != nil {
					fmt.Fprintf(os.Stderr, "warn: wal_checkpoint failed: %v\n", perr)
				} else {
					fmt.Fprintf(os.Stderr, "writer: checkpoint after %d inserts (%s)\n", ic, time.Since(cpStart).Round(time.Millisecond))
				}
			}
		}
		writerDone <- nil
	}()

	sem := make(chan struct{}, fetchConcurrency)
	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error
	var done atomic.Int64
	for _, j := range jobs {
		j := j
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			for _, r := range j.ranges {
				if ferr := fetchAndQueueRange(uid.String(), j.base, r.start, r.end, writeQueue); ferr != nil {
					errOnce.Do(func() { firstErr = fmt.Errorf("%sUSDT: %w", j.base, ferr) })
					return
				}
			}
			n := done.Add(1)
			fmt.Fprintf(os.Stderr, "[%d/%d] done %sUSDT (writer has %d rows)\n", n, len(jobs), j.base, writtenRows.Load())
		}()
	}
	wg.Wait()
	close(writeQueue)
	if werr := <-writerDone; werr != nil && firstErr == nil {
		firstErr = werr
	}
	return firstErr
}

type fetchRange struct{ start, end time.Time }

// planMissingRanges queries the cache once per pair and returns slices that
// aren't yet covered, INCLUDING interior gaps (so a previously-killed run that
// inserted partial pre-window data doesn't get incorrectly skipped). Any gap
// between consecutive cached candles wider than 2 minutes triggers a refetch.
func planMissingRanges(base string, requestStart, requestEnd time.Time) []fetchRange {
	cached, _ := dbcandle.Series(exchangeName, base, "USDT", dbIntervalS, "spot", requestStart, requestEnd)
	if len(cached.Candles) == 0 {
		return []fetchRange{{requestStart, requestEnd}}
	}
	cs := append([]dbcandle.Candle(nil), cached.Candles...)
	sort.Slice(cs, func(i, j int) bool { return cs[i].Timestamp.Before(cs[j].Timestamp) })
	var out []fetchRange
	// pre-window slice
	if requestStart.Before(cs[0].Timestamp) {
		out = append(out, fetchRange{requestStart, cs[0].Timestamp})
	}
	// interior gaps: any minute-boundary gap > 2 minutes is a missing slice
	for i := 1; i < len(cs); i++ {
		gap := cs[i].Timestamp.Sub(cs[i-1].Timestamp)
		if gap > 2*time.Minute {
			out = append(out, fetchRange{cs[i-1].Timestamp.Add(time.Minute), cs[i].Timestamp})
		}
	}
	// post-window slice
	last := cs[len(cs)-1].Timestamp
	if last.Before(requestEnd.Add(-time.Minute)) {
		out = append(out, fetchRange{last.Add(time.Minute), requestEnd})
	}
	return out
}

// fetchAndQueueRange paginates Binance klines for [start, end) and hands off
// batches of insertBatchSize candles to the writer queue. Each handoff
// creates a fresh item so the writer owns its own slice and the fetcher's
// scratch buffer can be reused without races. endTime is passed as end-1 ms
// to keep the range half-open and avoid overlap with adjacent cached candles.
func fetchAndQueueRange(exchangeID, base string, start, end time.Time, queue chan<- *dbcandle.Item) error {
	mkItem := func() *dbcandle.Item {
		return &dbcandle.Item{
			ExchangeID: exchangeID, Base: base, Quote: "USDT",
			Interval: dbIntervalS, Asset: "spot",
		}
	}
	item := mkItem()
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	for startMs < endMs {
		url := fmt.Sprintf("%s?symbol=%sUSDT&interval=1m&startTime=%d&endTime=%d&limit=%d",
			binanceKlines, base, startMs, endMs-1, klineMaxLimit)
		var rows [][]any
		if err := binanceGet(url, &rows); err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			ts := int64(r[0].(float64))
			o, _ := strconv.ParseFloat(r[1].(string), 64)
			h, _ := strconv.ParseFloat(r[2].(string), 64)
			l, _ := strconv.ParseFloat(r[3].(string), 64)
			c, _ := strconv.ParseFloat(r[4].(string), 64)
			v, _ := strconv.ParseFloat(r[5].(string), 64)
			item.Candles = append(item.Candles, dbcandle.Candle{
				Timestamp: time.UnixMilli(ts).UTC(),
				Open:      o, High: h, Low: l, Close: c, Volume: v,
			})
		}
		if len(item.Candles) >= insertBatchSize {
			queue <- item // writer takes ownership; fetcher allocs fresh
			item = mkItem()
		}
		last := int64(rows[len(rows)-1][0].(float64))
		startMs = last + 60_000
	}
	if len(item.Candles) > 0 {
		queue <- item
	}
	return nil
}

// binanceGet performs a GET with exponential backoff on 429/418 responses
// (rate limit / IP ban respectively); honors Retry-After if present.
func binanceGet(url string, out any) error {
	for attempt := 0; attempt < 6; attempt++ {
		resp, err := binanceClient.Get(url)
		if err != nil {
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode == 418 {
			ra := resp.Header.Get("Retry-After")
			sec := 1 << attempt
			if v, _ := strconv.Atoi(ra); v > 0 {
				sec = v
			}
			resp.Body.Close()
			fmt.Fprintf(os.Stderr, "rate-limited (HTTP %d), sleeping %ds\n", resp.StatusCode, sec)
			time.Sleep(time.Duration(sec) * time.Second)
			continue
		}
		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		return json.Unmarshal(body, out)
	}
	return fmt.Errorf("exhausted retries")
}

// bulkInsertCandles replaces dbcandle.Insert (which serializes one INSERT per
// candle via sqlboiler) with multi-VALUES INSERT statements (multiple rows
// per Exec) inside a single transaction. Empirically ~30-100x faster for
// large batches; necessary to keep up with 21 concurrent fetchers feeding
// the writer queue. Multi-VALUES batch size is bounded by sqlite's default
// 999-parameter limit (12 params/row → max 83 rows per statement).
func bulkInsertCandles(item *dbcandle.Item) error {
	if len(item.Candles) == 0 {
		return nil
	}
	db := database.DB.SQL
	if db == nil {
		return fmt.Errorf("database not initialised")
	}
	const rowsPerStmt = 80 // 80*12 = 960 params, under sqlite's 999 default
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	intervalStr := strconv.FormatInt(item.Interval, 10)
	base := strings.ToUpper(item.Base)
	quote := strings.ToUpper(item.Quote)
	asset := strings.ToLower(item.Asset)

	// Build the multi-VALUES placeholder string once per statement size.
	rowPlaceholder := "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	fullPlaceholders := strings.Repeat(rowPlaceholder+",", rowsPerStmt-1) + rowPlaceholder
	fullStmt := "INSERT OR IGNORE INTO candle (id, exchange_name_id, Base, Quote, Interval, Asset, Timestamp, Open, High, Low, Close, Volume) VALUES " + fullPlaceholders
	fullPrep, err := tx.PrepareContext(ctx, fullStmt)
	if err != nil {
		_ = tx.Rollback()
		return err
	}

	args := make([]any, 0, rowsPerStmt*12)
	flush := func(prep *sql.Stmt, rows int) error {
		if rows == 0 {
			return nil
		}
		_, eerr := prep.ExecContext(ctx, args[:rows*12]...)
		args = args[:0]
		return eerr
	}

	rowsInBatch := 0
	for i := range item.Candles {
		c := &item.Candles[i]
		u, uerr := uuid.NewV4()
		if uerr != nil {
			_ = fullPrep.Close()
			_ = tx.Rollback()
			return uerr
		}
		ts := c.Timestamp.UTC().Format(time.RFC3339)
		args = append(args, u.String(), item.ExchangeID, base, quote, intervalStr, asset, ts, c.Open, c.High, c.Low, c.Close, c.Volume)
		rowsInBatch++
		if rowsInBatch == rowsPerStmt {
			if eerr := flush(fullPrep, rowsInBatch); eerr != nil {
				_ = fullPrep.Close()
				_ = tx.Rollback()
				return eerr
			}
			rowsInBatch = 0
		}
	}
	_ = fullPrep.Close()
	// Tail rows that don't fill a full batch — single-row inserts in a loop
	// (small leftover, not perf-critical).
	if rowsInBatch > 0 {
		tailStmt, terr := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO candle (id, exchange_name_id, Base, Quote, Interval, Asset, Timestamp, Open, High, Low, Close, Volume) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
		if terr != nil {
			_ = tx.Rollback()
			return terr
		}
		for i := 0; i < rowsInBatch; i++ {
			off := i * 12
			if _, eerr := tailStmt.ExecContext(ctx, args[off:off+12]...); eerr != nil {
				_ = tailStmt.Close()
				_ = tx.Rollback()
				return eerr
			}
		}
		_ = tailStmt.Close()
	}
	return tx.Commit()
}
