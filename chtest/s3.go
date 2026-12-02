package chtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// S3 is an object store in the test process speaking as much of the S3
// API as ClickHouse's s3 table function uses to write a small object and
// read it back: HEAD, PUT and GET of one object, path-style, credentials
// accepted unchecked. A multipart upload (over 32 MiB by default) is
// answered 501, failing the test that tried.
//
// It listens on the address ClickHouse sees this process connect from,
// which is one ClickHouse can reach it at: the host's own address on the
// container network for a server in Docker, the loopback address for a
// local one.
type S3 struct {
	// URL is the bucket's URL as ClickHouse reaches it, ending in "/".
	URL string

	mu      sync.Mutex
	objects map[string][]byte // by key under the bucket
}

// Bucket is the one bucket an S3 serves.
const Bucket = "flowsvc-test"

// NewS3 starts an S3 that ClickHouse, as c reaches it, can reach.
func NewS3(t testing.TB, c *ch.Client) *S3 {
	t.Helper()
	var addr proto.ColIPv6
	err := c.Do(context.Background(), ch.Query{
		Body:   "SELECT address FROM system.processes WHERE query_id = queryID()",
		Result: proto.Results{{Name: "address", Data: &addr}},
	})
	if err != nil || addr.Rows() != 1 {
		t.Fatalf("chtest: the address ClickHouse sees: %v", err)
	}
	host := netip.AddrFrom16(addr.Row(0)).Unmap().String()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("chtest: listen where ClickHouse sees this process (%s): %v", host, err)
	}
	s := &S3{URL: "http://" + ln.Addr().String() + "/" + Bucket + "/", objects: map[string][]byte{}}
	srv := &http.Server{Handler: s}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}

func (s *S3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.URL.Path, "/"+Bucket+"/")
	if !ok || key == "" || r.URL.RawQuery != "" {
		http.Error(w, "not supported by chtest.S3", http.StatusNotImplemented)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodHead, http.MethodGet:
		b, ok := s.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"chtest"`)
		http.ServeContent(w, r, key, time.Time{}, bytes.NewReader(b))
	case http.MethodPut:
		b, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.objects[key] = b
		w.Header().Set("ETag", `"chtest"`)
	default:
		http.Error(w, "not supported by chtest.S3", http.StatusNotImplemented)
	}
}

// Object returns the object at key and whether there is one.
func (s *S3) Object(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.objects[key]
	return b, ok
}

// Keys returns every object's key, sorted.
func (s *S3) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.objects {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// RequireNamedCollections skips the test, or fails it under
// FLOWSVC_REQUIRE_EXPORTS, unless the test user may create named
// collections: on the dev stack and in CI, deploy/dev/clickhouse-admin.xml
// gives it that.
func RequireNamedCollections(t testing.TB, c *ch.Client) {
	t.Helper()
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "chtest_probe_" + hex.EncodeToString(b[:])
	err := c.Do(context.Background(), ch.Query{Body: "CREATE NAMED COLLECTION " + name + " AS probe = '1'"})
	if err == nil {
		Exec(t, c, "DROP NAMED COLLECTION "+name)
		return
	}
	if os.Getenv("FLOWSVC_REQUIRE_EXPORTS") != "" {
		t.Fatalf("chtest: FLOWSVC_REQUIRE_EXPORTS is set and the test user may not create named collections: %v", err)
	}
	t.Skipf("chtest: the test user may not create named collections (%v); give it named_collection_control, as deploy/dev/clickhouse-admin.xml does", err)
}
