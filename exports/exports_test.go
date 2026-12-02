package exports

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/query"
)

func TestIDs(t *testing.T) {
	a, b := NewID(), NewID()
	if !ValidID(a) || !ValidID(b) || a == b {
		t.Errorf("NewID = %q, %q", a, b)
	}
	for _, id := range []string{"", "00", strings.ToUpper(a), a + "0", a[:31] + "g", "../" + a[3:]} {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true", id)
		}
	}
}

func TestObjectKey(t *testing.T) {
	at := time.Date(2026, 11, 30, 23, 59, 0, 0, time.FixedZone("x", -3600))
	for tenant, want := range map[string]string{
		"noc":      "noc/2026-12-01/ab.parquet",
		"a-b_C9":   "a-b_C9/2026-12-01/ab.parquet",
		"default":  "default/2026-12-01/ab.parquet",
		"..":       "~2e2e/2026-12-01/ab.parquet",
		"a/b c":    "~612f622063/2026-12-01/ab.parquet",
		"":         "~/2026-12-01/ab.parquet",
		"déjà":     "~64c3a96ac3a0/2026-12-01/ab.parquet",
		"%2E":      "~253245/2026-12-01/ab.parquet",
		"~6e6f63":  "~7e366536663633/2026-12-01/ab.parquet",
		"x\x00y\n": "~780079" + "0a/2026-12-01/ab.parquet",
	} {
		if got := ObjectKey(tenant, at, "ab", query.ExportParquet); got != want {
			t.Errorf("ObjectKey(%q) = %q, want %q", tenant, got, want)
		}
		if seg, _, _ := strings.Cut(ObjectKey(tenant, at, "ab", query.ExportParquet), "/"); !regexp.MustCompile(`^~?[A-Za-z0-9_-]*$`).MatchString(seg) {
			t.Errorf("ObjectKey(%q)'s tenant segment %q needs escaping in a URL", tenant, seg)
		}
	}
	if got := ObjectKey("noc", at, "ab", query.ExportCSV); got != "noc/2026-12-01/ab.csv" {
		t.Errorf("csv key = %q", got)
	}
}

func TestAt(t *testing.T) {
	deadline := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, state := range []State{Queued, Running} {
		j := Job{State: state, Deadline: deadline}
		if got := j.At(deadline.Add(Grace)); got.State != state {
			t.Errorf("%s at its deadline plus grace: %s", state, got.State)
		}
		got := j.At(deadline.Add(Grace + time.Second))
		if got.State != Failed || got.Error != Abandoned || !got.FinishedAt.Equal(deadline) {
			t.Errorf("%s past its deadline plus grace: %+v", state, got)
		}
	}
	for _, state := range []State{Done, Failed} {
		j := Job{State: state, Deadline: deadline, Error: "x"}
		if got := j.At(deadline.Add(time.Hour)); got.State != state || got.Error != "x" {
			t.Errorf("%s long past its deadline: %+v", state, got)
		}
	}
}

// user creates a ClickHouse user holding roles, and returns a client
// connected as it.
func user(t *testing.T, c *ch.Client, roles string) *ch.Client {
	t.Helper()
	var b [6]byte
	_, _ = rand.Read(b[:])
	name, pass := "ex_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, c, "CREATE USER "+name+" IDENTIFIED WITH sha256_password BY '"+pass+"'")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + name})
			c2.Close()
		}
	})
	chtest.Exec(t, c, "GRANT "+roles+" TO "+name)
	chtest.Exec(t, c, "SET DEFAULT ROLE "+roles+" TO "+name)
	o := chtest.Options()
	o.User, o.Password = name, pass
	u, err := ch.Dial(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	return u
}

func deploy(t *testing.T) (*ch.Client, string) {
	t.Helper()
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	return c, db
}

// TestStore: a job's newest row is the job, a tenant sees only its own
// jobs, newest first, and every field survives the round trip, through a
// flow_ref user as flow-api writes them.
func TestStore(t *testing.T) {
	c, db := deploy(t)
	st := NewStore(user(t, c, "flow_ref"), db)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	queued := Job{
		Tenant: "noc", ID: NewID(), CreatedBy: "ops", State: Queued, Format: query.ExportCSV,
		From: t0.Add(-time.Hour), To: t0.Add(123456789), Filter: `{"dimension":"dst_port","op":"in","values":[443]}`,
		ObjectKey: "noc/2026-11-30/x.csv", CreatedAt: t0, Deadline: t0.Add(10 * time.Minute), UpdatedAt: t0.Add(1),
	}
	running := queued
	running.State, running.StartedAt, running.UpdatedAt = Running, t0.Add(time.Second), t0.Add(2)
	done := running
	done.State, done.Rows, done.Bytes, done.FinishedAt, done.UpdatedAt = Done, 12, 3456, t0.Add(2*time.Second), t0.Add(3)
	// Written out of order: the newest updated_at wins, not the last write.
	for _, j := range []Job{queued, done, running} {
		if err := st.Put(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Get(ctx, "noc", queued.ID)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if *got != done {
		t.Errorf("Get =\n %+v\nwant\n %+v", *got, done)
	}
	for _, q := range [][2]string{{"other", queued.ID}, {"noc", NewID()}, {"noc", "' OR 1 = 1 --"}, {"noc' OR '1' = '1", queued.ID}} {
		if j, err := st.Get(ctx, q[0], q[1]); err != nil || j != nil {
			t.Errorf("Get(%q, %q) = %+v, %v; want none", q[0], q[1], j, err)
		}
	}

	older := Job{Tenant: "noc", ID: NewID(), State: Failed, Format: query.ExportParquet, From: t0, To: t0.Add(time.Hour),
		Error: "no", CreatedAt: t0.Add(-time.Minute), Deadline: t0, UpdatedAt: t0}
	other := older
	other.Tenant, other.ID = "other", NewID()
	for _, j := range []Job{older, other} {
		if err := st.Put(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.List(ctx, "noc", 10)
	if err != nil || len(list) != 2 || list[0].ID != done.ID || list[1].ID != older.ID || list[0].State != Done {
		t.Errorf("List = %+v, %v", list, err)
	}
	if list, err := st.List(ctx, "noc", 1); err != nil || len(list) != 1 || list[0].ID != done.ID {
		t.Errorf("List limit 1 = %+v, %v", list, err)
	}
	if list, err := st.List(ctx, "nobody", 10); err != nil || len(list) != 0 {
		t.Errorf("List of a tenant with none = %+v, %v", list, err)
	}
}

// TestTenantsCannotReadJobs: a tenant's user, holding flow_read and
// flow_export, can neither read nor write export_jobs.
func TestTenantsCannotReadJobs(t *testing.T) {
	c, db := deploy(t)
	u := user(t, c, "flow_read, flow_export")
	var n proto.ColUInt64
	err := u.Do(context.Background(), ch.Query{Body: "SELECT count() FROM " + db + ".export_jobs", Result: proto.Results{{Name: "count()", Data: &n}}})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("tenant reading export_jobs: %v, want ACCESS_DENIED", err)
	}
	// Plain SQL, so the refusal is the server's: a native insert can fail
	// in the client first, preparing its columns against the header.
	err = u.Do(context.Background(), ch.Query{Body: "INSERT INTO " + db + ".export_jobs (tenant, id) VALUES ('noc', 'x')"})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		grants := chtest.Strings(t, c, "SHOW GRANTS FOR flow_read, flow_export")
		t.Errorf("tenant writing export_jobs: %v, want ACCESS_DENIED; the roles' grants: %q", err, grants)
	}
}
