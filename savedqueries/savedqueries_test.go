package savedqueries

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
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

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"Top talkers":                     "Top talkers",
		"  ams1 → fra1, TCP\t ":           "ams1 → fra1, TCP",
		strings.Repeat("é", MaxNameRunes): strings.Repeat("é", MaxNameRunes),
	} {
		if got, err := CleanName(in); err != nil || got != want {
			t.Errorf("CleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", strings.Repeat("x", MaxNameRunes+1), "a\x00b", "a\nb", "\xff"} {
		if got, err := CleanName(in); err == nil {
			t.Errorf("CleanName(%q) = %q, want an error", in, got)
		}
	}
}

func TestCheckLink(t *testing.T) {
	for _, ok := range []string{
		"/flows/explore",
		"/flows/explore?q=eyJ3aW5kb3ciOiIxaCJ9&view=top",
		"/flows/sites?q=eyJ9&src=&dst=ams1",
		"/flows/exporters/2001:db8::1?window=24h",
		"/flows/search?q=a%2Bb",
	} {
		if err := CheckLink(ok); err != nil {
			t.Errorf("CheckLink(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{
		"",
		"/flows",
		"flows/explore",
		"/routing/as/64496",
		"https://example.com/flows/explore",
		"//example.com/flows/explore",
		"/flows//example.com",
		"/flows/../routing/as/1",
		"/flows/./explore",
		"/flows/explore#top",
		"/flows/explore\\..\\x",
		"/flows/explore?q=a b",
		"/flows/explore\n",
		"/flows/explore?q=%zz",
		"/flows/" + strings.Repeat("x", MaxLinkBytes),
	} {
		if err := CheckLink(bad); err == nil {
			t.Errorf("CheckLink(%q) = nil, want an error", bad)
		}
	}
}

// user creates a ClickHouse user holding roles, and returns a client
// connected as it.
func user(t *testing.T, c *ch.Client, roles string) *ch.Client {
	t.Helper()
	var b [6]byte
	_, _ = rand.Read(b[:])
	name, pass := "sq_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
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

// TestStore: a query's newest row is the query, a deleted one is gone, a
// tenant sees only its own, by name, and every field survives the round
// trip, through a flow_ref user as flow-api writes them.
func TestStore(t *testing.T) {
	c, db := deploy(t)
	st := NewStore(user(t, c, "flow_ref"), db)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	saved := Query{
		Tenant: "noc", ID: NewID(), Name: "web, ams1 to fra1", Link: "/flows/explore?q=eyJ9&view=top",
		CreatedBy: "ops", CreatedAt: t0, UpdatedBy: "ops", UpdatedAt: t0.Add(1),
	}
	renamed := saved
	renamed.Name, renamed.UpdatedBy, renamed.UpdatedAt = "Web: ams1 to fra1", "lead", t0.Add(2)
	// Written out of order: the newest updated_at wins, not the last write.
	for _, q := range []Query{renamed, saved} {
		if err := st.Put(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Get(ctx, "noc", saved.ID)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if *got != renamed {
		t.Errorf("Get =\n %+v\nwant\n %+v", *got, renamed)
	}
	for _, q := range [][2]string{{"other", saved.ID}, {"noc", NewID()}, {"noc", "' OR 1 = 1 --"}, {"noc' OR '1' = '1", saved.ID}} {
		if got, err := st.Get(ctx, q[0], q[1]); err != nil || got != nil {
			t.Errorf("Get(%q, %q) = %+v, %v; want none", q[0], q[1], got, err)
		}
	}

	another := Query{Tenant: "noc", ID: NewID(), Name: "all TCP", Link: "/flows/sites", CreatedBy: "ops", CreatedAt: t0, UpdatedBy: "ops", UpdatedAt: t0}
	gone := Query{Tenant: "noc", ID: NewID(), Name: "old", Link: "/flows/search", CreatedBy: "ops", CreatedAt: t0, UpdatedBy: "ops", UpdatedAt: t0}
	elsewhere := another
	elsewhere.Tenant, elsewhere.ID = "other", NewID()
	for _, q := range []Query{another, gone, elsewhere} {
		if err := st.Put(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	deleted := gone
	deleted.Deleted, deleted.UpdatedAt = true, t0.Add(1)
	if err := st.Put(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Get(ctx, "noc", gone.ID); err != nil || got != nil {
		t.Errorf("Get of a deleted query = %+v, %v; want none", got, err)
	}
	list, err := st.List(ctx, "noc", 10)
	if err != nil || len(list) != 2 || list[0].ID != another.ID || list[1].ID != saved.ID {
		t.Errorf("List = %+v, %v; want all TCP, then Web (by name, ignoring case)", list, err)
	}
	if list, err := st.List(ctx, "noc", 1); err != nil || len(list) != 1 {
		t.Errorf("List limit 1 = %+v, %v", list, err)
	}
	if list, err := st.List(ctx, "nobody", 10); err != nil || len(list) != 0 {
		t.Errorf("List of a tenant with none = %+v, %v", list, err)
	}
}

// TestTenantsCannotReadSavedQueries: a tenant's user, holding flow_read
// and flow_export, can neither read nor write saved_queries.
func TestTenantsCannotReadSavedQueries(t *testing.T) {
	c, db := deploy(t)
	u := user(t, c, "flow_read, flow_export")
	var n proto.ColUInt64
	err := u.Do(context.Background(), ch.Query{Body: "SELECT count() FROM " + db + ".saved_queries", Result: proto.Results{{Name: "count()", Data: &n}}})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("tenant reading saved_queries: %v, want ACCESS_DENIED", err)
	}
	err = u.Do(context.Background(), ch.Query{Body: "INSERT INTO " + db + ".saved_queries (tenant, id) VALUES ('noc', 'x')"})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("tenant writing saved_queries: %v, want ACCESS_DENIED", err)
	}
}
