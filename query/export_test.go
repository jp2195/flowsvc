package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/chpool"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
)

func TestExportSQL(t *testing.T) {
	r := ExportRequest{TimeRange: day, Format: ExportParquet, Collection: "flowsvc_exports", Key: "noc/2026-11-30/x.parquet",
		Filter: ptr(cond("dst_site", OpIn, "ams1' OR 1=1 --"))}
	body, ps, err := exportSQL("flows", r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(body, "INSERT INTO FUNCTION s3(flowsvc_exports, filename = {p0:String}, format = 'Parquet') SELECT ") {
		t.Errorf("SQL starts %q", body[:min(len(body), 120)])
	}
	// Caller text and the key travel as parameters, never in the SQL.
	for _, s := range []string{"ams1", "noc/2026"} {
		if strings.Contains(body, s) {
			t.Errorf("SQL carries %q:\n%s", s, body)
		}
	}
	if len(ps) != 2 || ps[0].Value != "'noc/2026-11-30/x.parquet'" {
		t.Errorf("parameters %+v", ps)
	}
	// The inner select filters on raw's columns; every alias there is f_.
	if m := regexp.MustCompile(` AS ([a-z_]+)`).FindAllStringSubmatch(body[strings.Index(body, "FROM (")+6:], -1); len(m) == 0 {
		t.Error("no inner aliases")
	} else {
		for _, a := range m {
			if !strings.HasPrefix(a[1], "f_") {
				t.Errorf("inner alias %q would shadow a column", a[1])
			}
		}
	}
	csv := r
	csv.Format = ExportCSV
	if body, _, _ := exportSQL("flows", csv); !strings.Contains(body, "format = 'CSVWithNames'") {
		t.Errorf("csv SQL: %s", body)
	}

	for name, mod := range map[string]func(*ExportRequest){
		"collection with SQL": func(r *ExportRequest) { r.Collection = "c, url = 'http://example.com/'" },
		"empty collection":    func(r *ExportRequest) { r.Collection = "" },
		"collection digit":    func(r *ExportRequest) { r.Collection = "1c" },
		"no key":              func(r *ExportRequest) { r.Key = "" },
		"format":              func(r *ExportRequest) { r.Format = "xlsx" },
		"over a week":         func(r *ExportRequest) { r.TimeRange.To = r.TimeRange.From.Add(MaxRawRange + time.Nanosecond) },
		"empty range":         func(r *ExportRequest) { r.TimeRange.To = r.TimeRange.From },
		"bad filter":          func(r *ExportRequest) { r.Filter = ptr(cond("nope", OpIn, 1)) },
	} {
		bad := r
		mod(&bad)
		if _, _, err := exportSQL("flows", bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	week := r
	week.TimeRange.To = week.TimeRange.From.Add(MaxRawRange)
	if _, _, err := exportSQL("flows", week); err != nil {
		t.Errorf("exactly a week: %v", err)
	}
}

// TestExportColumnsAreTheFlowsFields: a file has GET /v1/flows' fields, in
// its order, in both formats.
func TestExportColumnsAreTheFlowsFields(t *testing.T) {
	var want []string
	for _, c := range flowColumns() {
		want = append(want, c.name)
	}
	for _, f := range ExportFormats {
		var got []string
		for _, c := range exportColumns(f) {
			got = append(got, c.name)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", f, got, want)
		}
	}
}

// selectPart is an export's SELECT, without the INSERT INTO FUNCTION that
// writes it, so it can run where there is no object storage.
func selectPart(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, ") SELECT ")
	if i < 0 {
		t.Fatalf("no SELECT in %s", body)
	}
	return body[i+2:]
}

// TestExportRowsLive: what an export selects is exactly the flows a search
// returns, oldest first, with the API's values: plain addresses, the
// flow type's name, RFC 3339 nanosecond times in CSV and UTC timestamps in
// Parquet.
func TestExportRowsLive(t *testing.T) {
	l := setupLive(t)
	// One insert: Flows reads a single result block.
	l.insert(t, append(testFlows[:len(testFlows):len(testFlows)],
		flow{at: 90*time.Minute + 123456789, src: "192.0.2.77", dst: "2001:db8::7", srcPort: 7, bytes: 1, packets: 1})...)
	tr := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	filter := ptr(cond("dst_as", OpNotIn, 64512))
	page, err := l.q.Flows(context.Background(), FlowsRequest{TimeRange: tr, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	body, ps, err := exportSQL(l.db, ExportRequest{TimeRange: tr, Filter: filter, Format: ExportCSV, Collection: "unused", Key: "k"})
	if err != nil {
		t.Fatal(err)
	}
	var row proto.ColStr
	var got []string
	err = l.c.Do(context.Background(), ch.Query{
		Body: "SELECT formatRow('CSV', *) FROM (" + selectPart(t, body) + ")", Parameters: ps,
		Result: proto.Results{{Name: "", Data: &row}},
		OnResult: func(context.Context, proto.Block) error {
			for i := range row.Rows() {
				got = append(got, strings.TrimSuffix(row.Row(i), "\n"))
			}
			row.Reset()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := len(page.Flows) - 1; i >= 0; i-- {
		f := page.Flows[i]
		ts := func(t time.Time) string { return `"` + t.UTC().Format("2006-01-02T15:04:05.000000000Z") + `"` }
		q := func(s string) string { return `"` + s + `"` }
		want = append(want, strings.Join([]string{
			ts(f.Time), ts(f.FlowStart), ts(f.FlowEnd), q(f.ExporterIP), q(f.ExporterName), q(f.ExporterSite), q(f.FlowType),
			q(f.SrcAddr), q(f.DstAddr), fmt.Sprint(f.SrcPort), fmt.Sprint(f.DstPort), fmt.Sprint(f.Proto), fmt.Sprint(f.TCPFlags),
			fmt.Sprint(f.Bytes), fmt.Sprint(f.Packets), fmt.Sprint(f.SamplingRate), fmt.Sprint(f.InIf), fmt.Sprint(f.OutIf),
			fmt.Sprint(f.SrcAS), fmt.Sprint(f.DstAS), q(f.SrcSite), q(f.DstSite), q(f.SrcRole), q(f.DstRole), q(f.NextHop),
			fmt.Sprint(f.SrcVLAN), fmt.Sprint(f.DstVLAN),
		}, ","))
	}
	if len(page.Flows) != 5 || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("export rows:\n%s\nwant (the search's, oldest first):\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(strings.Join(got, "\n"), `"192.0.2.77","2001:db8::7"`) || !strings.Contains(got[len(got)-1], ".123456789Z") {
		t.Errorf("addresses or nanoseconds lost: %s", got[len(got)-1])
	}

	// Parquet: the same columns, times typed as UTC timestamps.
	body, _, _ = exportSQL(l.db, ExportRequest{TimeRange: tr, Format: ExportParquet, Collection: "unused", Key: "k"})
	var typeOf []string
	for _, c := range exportColumns(ExportParquet) {
		typeOf = append(typeOf, "concat('"+c.name+" ', toTypeName("+c.name+"))")
	}
	types := chtest.Strings(t, l.c, "SELECT arrayJoin(["+strings.Join(typeOf, ", ")+"]) FROM (SELECT * FROM ("+selectPart(t, body)+") LIMIT 1)")
	wantTypes := map[string]string{"ts": "DateTime64(9, 'UTC')", "flow_end": "DateTime64(9, 'UTC')", "src_addr": "String",
		"flow_type": "String", "exporter_site": "String", "bytes": "UInt64", "src_port": "UInt16"}
	for _, nt := range types {
		name, typ, _ := strings.Cut(nt, " ")
		if w, ok := wantTypes[name]; ok && typ != w {
			t.Errorf("parquet %s is %s, want %s", name, typ, w)
		}
		delete(wantTypes, name)
	}
	if len(types) != len(exportColumns(ExportParquet)) || len(wantTypes) != 0 {
		t.Errorf("parquet columns %v; missing %v", types, wantTypes)
	}
}

// exportUser creates a tenant's user the way docs/tenants.md does
// (readonly = 2, flow_read and flow_export), given the export grants
// docs/exports.md has a deployment add when grant is set, and returns a Q
// running as it.
func exportUser(t *testing.T, l *live, grant func(user string)) *Q {
	t.Helper()
	var b [6]byte
	_, _ = rand.Read(b[:])
	user, pass := "qe_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, l.c, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+pass+"' SETTINGS readonly = 2")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + user})
			c2.Close()
		}
	})
	chtest.Exec(t, l.c, "GRANT flow_read, flow_export TO "+user)
	chtest.Exec(t, l.c, "SET DEFAULT ROLE flow_read, flow_export TO "+user)
	if grant != nil {
		grant(user)
	}
	o := chtest.Options()
	o.User, o.Password, o.Database = user, pass, l.db
	pool, err := chpool.New(context.Background(), chpool.Options{ClientOptions: o, MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return New(pool, l.db)
}

// TestExportLive: ClickHouse writes the file to object storage as the
// tenant's user, through the named collection, and Export reports the
// rows and the object's size exactly. Without the grants the export is
// denied, and the file is nowhere.
func TestExportLive(t *testing.T) {
	l := setupLive(t)
	chtest.RequireNamedCollections(t, l.c)
	s3 := chtest.NewS3(t, l.c)
	nc := "nc_" + l.db
	chtest.Exec(t, l.c, "CREATE NAMED COLLECTION "+nc+" AS url = '"+s3.URL+"' NOT OVERRIDABLE, "+
		"access_key_id = 'test' NOT OVERRIDABLE, secret_access_key = 'test' NOT OVERRIDABLE")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP NAMED COLLECTION IF EXISTS " + nc})
			c2.Close()
		}
	})
	l.insert(t, testFlows...)
	tr := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}

	denied := exportUser(t, l, nil)
	_, err := denied.Export(context.Background(), ExportRequest{TimeRange: tr, Format: ExportCSV, Collection: nc, Key: "denied.csv"})
	var de *DeniedError
	if !errors.As(err, &de) {
		t.Errorf("without the grants: %v, want a DeniedError", err)
	}

	q := exportUser(t, l, func(user string) {
		chtest.Exec(t, l.c, "GRANT NAMED COLLECTION ON "+nc+" TO "+user)
		chtest.Exec(t, l.c, "GRANT WRITE ON S3('"+regexp.QuoteMeta(s3.URL)+".*') TO "+user)
	})
	filter := ptr(cond("src_addr", OpInCIDR, "198.51.100.0/24"))
	res, err := q.Export(context.Background(), ExportRequest{TimeRange: tr, Filter: filter, Format: ExportCSV, Collection: nc, Key: "noc/2026-12-01/~2e2e_x-1.csv"})
	if err != nil {
		t.Fatal(err)
	}
	csv, ok := s3.Object("noc/2026-12-01/~2e2e_x-1.csv")
	lines := strings.Split(strings.TrimSuffix(string(csv), "\n"), "\n")
	if !ok || res.Rows != 4 || res.Bytes != uint64(len(csv)) || len(lines) != 5 ||
		!strings.HasPrefix(lines[0], `"ts","flow_start","flow_end","exporter_ip",`) || !strings.Contains(lines[1], `"198.51.100.1","203.0.113.1",1000,443,6,`) {
		t.Errorf("csv: %+v, %d bytes stored (%v):\n%s", res, len(csv), s3.Keys(), csv)
	}

	res, err = q.Export(context.Background(), ExportRequest{TimeRange: tr, Format: ExportParquet, Collection: nc, Key: "noc/1.parquet"})
	if err != nil {
		t.Fatal(err)
	}
	pq, _ := s3.Object("noc/1.parquet")
	if res.Rows != 5 || res.Bytes != uint64(len(pq)) || !strings.HasPrefix(string(pq), "PAR1") {
		t.Errorf("parquet: %+v, %d bytes stored", res, len(pq))
	}
	// Read back by the admin, who may read object storage: a valid file
	// of the flows.
	back := chtest.Strings(t, l.c, "SELECT concat(toString(count()), ' ', toString(sum(bytes)), ' ', toString(min(ts)), ' ', any(src_addr)) "+
		"FROM s3('"+s3.URL+"noc/1.parquet', 'test', 'test', 'Parquet') WHERE src_addr = '2001:db8::1'")
	if want := fmt.Sprintf("1 10 %s 2001:db8::1", l.base.Add(3*time.Minute).Format("2006-01-02 15:04:05.000000000")); len(back) != 1 || back[0] != want {
		t.Errorf("parquet read back: %v, want %s", back, want)
	}

	// No rows is still a file: a header, or an empty Parquet file.
	empty := ptr(cond("src_as", OpIn, 1))
	res, err = q.Export(context.Background(), ExportRequest{TimeRange: tr, Filter: empty, Format: ExportCSV, Collection: nc, Key: "empty.csv"})
	if b, ok := s3.Object("empty.csv"); err != nil || res.Rows != 0 || !ok || res.Bytes != uint64(len(b)) || !strings.HasPrefix(string(b), `"ts",`) {
		t.Errorf("no rows: %+v %v, %q", res, err, b)
	}

	// The grant is to write, only under the collection's URL.
	err = q.do(context.Background(), ch.Query{Body: "SELECT count() FROM s3(" + nc + ", filename = 'noc/1.parquet', format = 'Parquet')",
		Result: proto.Results{{Name: "count()", Data: new(proto.ColUInt64)}}})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("tenant reading object storage: %v, want ACCESS_DENIED", err)
	}
	elsewhere := strings.Replace(s3.URL, "/"+chtest.Bucket+"/", "/other-bucket/", 1)
	err = q.do(context.Background(), ch.Query{Body: "INSERT INTO FUNCTION s3('" + elsewhere + "x.csv', 'k', 's', 'CSV') SELECT 1"})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("tenant writing outside the collection's URL: %v, want ACCESS_DENIED", err)
	}
	err = q.do(context.Background(), ch.Query{Body: "INSERT INTO FUNCTION s3(" + nc + ", url = '" + elsewhere + "', filename = 'x.csv', format = 'CSV') SELECT 1"})
	if err == nil {
		t.Error("tenant overrode the collection's url")
	}
	if keys := s3.Keys(); strings.Join(keys, ",") != "empty.csv,noc/1.parquet,noc/2026-12-01/~2e2e_x-1.csv" {
		t.Errorf("objects %v", keys)
	}
}
