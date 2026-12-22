package query

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// heldTTL is how long what a table holds is remembered. It moves by the
// minute, so asking for every query would tell little more.
const heldTTL = 10 * time.Second

// heldCache remembers, per source, the time its flows begin and end.
type heldCache struct {
	mu sync.Mutex
	by map[Source]heldAt
}

type heldAt struct {
	oldest, newest time.Time
	asked          time.Time
}

// complete returns the part of pl's range whose flows are all stored: not
// before the oldest flows its source keeps, and not after the newest minute
// any flow is stored in, which is still filling. It is empty, From equal to
// To, when the source holds none of the range.
//
// The end comes from what is stored and not from the clock, so it also
// stops where a stopped or late flow-writer did.
func (q *Q) complete(ctx context.Context, pl plan) (TimeRange, error) {
	h, err := q.held(ctx, pl.source)
	if err != nil {
		return TimeRange{}, err
	}
	clamp := func(t, lo, hi time.Time) time.Time {
		if t.Before(lo) {
			return lo
		}
		if t.After(hi) {
			return hi
		}
		return t
	}
	from := clamp(h.oldest, pl.from, pl.to)
	return TimeRange{From: from, To: clamp(h.newest, from, pl.to)}, nil
}

// held reads the time src's flows begin, and the newest minute with a flow
// in it. Both are read in the tables' own order, from one end, so they cost
// the same however much is stored.
func (q *Q) held(ctx context.Context, src Source) (heldAt, error) {
	q.heldBy.mu.Lock()
	h, ok := q.heldBy.by[src]
	q.heldBy.mu.Unlock()
	if ok && time.Since(h.asked) < heldTTL {
		return h, nil
	}
	key := "ts"
	if src == SourceRaw {
		key = "toStartOfMinute(ts)"
	}
	end := func(table Source, key, dir string) string {
		return fmt.Sprintf("ifNull((SELECT toUnixTimestamp(%s) FROM %s.%s ORDER BY %s %s LIMIT 1), 0)", key, q.db, table, key, dir)
	}
	var oldest, newest proto.ColUInt64
	err := q.do(ctx, ch.Query{
		// The hourly rollup outlives the other: where only it has flows
		// left, its newest hour is the newest there is.
		Body: "SELECT toUInt64(" + end(src, key, "ASC") + ") AS oldest, toUInt64(greatest(" +
			end(SourceRollup1m, "ts", "DESC") + ", " + end(SourceRollup1h, "ts", "DESC") + ")) AS newest",
		Result: proto.Results{{Name: "oldest", Data: &oldest}, {Name: "newest", Data: &newest}},
	})
	if err != nil {
		return heldAt{}, err
	}
	h = heldAt{asked: time.Now()}
	if oldest.Rows() == 1 && oldest.Row(0) != 0 {
		h.oldest = time.Unix(int64(oldest.Row(0)), 0).UTC()
		h.newest = time.Unix(int64(newest.Row(0)), 0).UTC()
	}
	q.heldBy.mu.Lock()
	defer q.heldBy.mu.Unlock()
	if q.heldBy.by == nil {
		q.heldBy.by = map[Source]heldAt{}
	}
	q.heldBy.by[src] = h
	return h, nil
}
