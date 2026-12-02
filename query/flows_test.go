package query

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// datagram is n flows sharing one ts, as a datagram's flows do.
func datagram(at time.Duration, firstPort, n int) []flow {
	out := make([]flow, n)
	for i := range out {
		out[i] = flow{at: at, src: "198.51.100.1", dst: "203.0.113.1", srcAS: 64496, dstAS: 64511,
			srcPort: firstPort + i, bytes: 100, packets: 1}
	}
	return out
}

// TestFlowsPaging: paging through flows that share timestamps returns every
// flow exactly once, newest first, whatever the page size.
func TestFlowsPaging(t *testing.T) {
	l := setupLive(t)
	var all []flow
	all = append(all, datagram(10*time.Minute, 1000, 25)...)
	all = append(all, datagram(20*time.Minute, 2000, 25)...)
	all = append(all, datagram(20*time.Minute+time.Nanosecond, 3000, 3)...)
	all = append(all, flow{at: 30 * time.Minute, src: "2001:db8::1", dst: "2001:db8::2", srcPort: 4000, bytes: 1, packets: 1})
	l.insert(t, all...)
	tr := TimeRange{From: l.base, To: l.base.Add(time.Hour)}

	for _, size := range []int{1, 7, 25, 26, 53, 54, 1000} {
		var ports []string
		var last time.Time
		cur, pages := "", 0
		for {
			page, err := l.q.Flows(context.Background(), FlowsRequest{TimeRange: tr, Limit: size, Cursor: cur})
			if err != nil {
				t.Fatalf("size %d: %v", size, err)
			}
			pages++
			for _, f := range page.Flows {
				if !last.IsZero() && f.Time.After(last) {
					t.Errorf("size %d: %s after %s", size, f.Time, last)
				}
				last = f.Time
				ports = append(ports, fmt.Sprint(f.SrcPort))
			}
			if page.NextCursor == "" {
				break
			}
			if len(page.Flows) != size {
				t.Fatalf("size %d: a page of %d before the last", size, len(page.Flows))
			}
			cur = page.NextCursor
			if pages > 100 {
				t.Fatalf("size %d: no end", size)
			}
		}
		seen := map[string]int{}
		for _, p := range ports {
			seen[p]++
		}
		if len(ports) != len(all) || len(seen) != len(all) {
			t.Errorf("size %d: %d flows, %d distinct, want %d", size, len(ports), len(seen), len(all))
		}
		if wantPages := (len(all) + size - 1) / size; pages != wantPages && !(len(all)%size == 0 && pages == wantPages+1) {
			t.Errorf("size %d: %d pages, want %d", size, pages, wantPages)
		}
	}
}

func TestFlowsFields(t *testing.T) {
	l := setupLive(t)
	l.insert(t, testFlows...)
	tr := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	page, err := l.q.Flows(context.Background(), FlowsRequest{TimeRange: tr, Filter: ptr(cond("src_addr", OpInCIDR, "2001:db8::/32"))})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Flows) != 1 || page.NextCursor != "" {
		t.Fatalf("%d flows, cursor %q", len(page.Flows), page.NextCursor)
	}
	f := page.Flows[0]
	got := fmt.Sprintf("%s %s %s>%s %d>%d proto %d %dB %dp AS%d>AS%d if %d>%d nh %s",
		f.ExporterIP, f.FlowType, f.SrcAddr, f.DstAddr, f.SrcPort, f.DstPort, f.Proto, f.Bytes, f.Packets,
		f.SrcAS, f.DstAS, f.InIf, f.OutIf, f.NextHop)
	if want := "192.0.2.1 ipfix 2001:db8::1>2001:db8::2 4000>443 proto 6 10B 1p AS64498>AS64512 if 10>20 nh ::"; got != want {
		t.Errorf("flow:\n %s\nwant\n %s", got, want)
	}
	if !f.Time.Equal(l.base.Add(3 * time.Minute)) {
		t.Errorf("ts %s, want %s", f.Time, l.base.Add(3*time.Minute))
	}
}

func TestFlowsRefusals(t *testing.T) {
	l := setupLive(t)
	l.insert(t, datagram(time.Minute, 1, 5)...)
	tr := TimeRange{From: l.base, To: l.base.Add(time.Hour)}
	page, err := l.q.Flows(context.Background(), FlowsRequest{TimeRange: tr, Limit: 2})
	if err != nil || page.NextCursor == "" {
		t.Fatalf("%v, cursor %q", err, page.NextCursor)
	}
	ctx := context.Background()
	for name, r := range map[string]FlowsRequest{
		"over a week":        {TimeRange: TimeRange{From: l.base, To: l.base.Add(MaxRawRange + time.Second)}},
		"reversed":           {TimeRange: TimeRange{From: tr.To, To: tr.From}},
		"limit":              {TimeRange: tr, Limit: MaxFlowsLimit + 1},
		"garbage cursor":     {TimeRange: tr, Cursor: "not-a-cursor"},
		"cursor, new range":  {TimeRange: TimeRange{From: tr.From, To: tr.To.Add(time.Second)}, Cursor: page.NextCursor},
		"cursor, new filter": {TimeRange: tr, Cursor: page.NextCursor, Filter: ptr(cond("src_as", OpIn, 1))},
		"bad filter":         {TimeRange: tr, Filter: ptr(cond("src_as", OpInCIDR, "10.0.0.0/8"))},
		"forged skip": {TimeRange: tr, Cursor: cursor{TS: l.base.Add(time.Minute).UnixNano(), Skip: maxCursorSkip + 1,
			FP: fingerprint(tr.From, tr.To, nil)}.encode()},
		"negative skip": {TimeRange: tr, Cursor: cursor{TS: l.base.UnixNano(), Skip: -1, FP: fingerprint(tr.From, tr.To, nil)}.encode()},
	} {
		if _, err := l.q.Flows(ctx, r); !IsInvalid(err) {
			t.Errorf("%s: %v, want an InvalidError", name, err)
		} else if strings.Contains(err.Error(), "SELECT") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
