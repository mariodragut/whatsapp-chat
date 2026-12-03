package stock

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newServer mounts the dummy at /dummy/stock/ the way the web layer does.
func newServer(d *Dummy) (*httptest.Server, Service) {
	mux := http.NewServeMux()
	mux.Handle("/dummy/stock/", http.StripPrefix("/dummy/stock", d.Handler()))
	srv := httptest.NewServer(mux)
	return srv, NewHTTP(srv.URL+"/dummy/stock", srv.Client())
}

func TestCheckAndReserve(t *testing.T) {
	d, err := LoadDummy(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	srv, svc := newServer(d)
	defer srv.Close()
	ctx := context.Background()

	if n, err := svc.Check(ctx, "casti"); err != nil || n != 15 {
		t.Fatalf("casti = %d, %v", n, err)
	}
	if err := svc.Reserve(ctx, "casti", 10, 1); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Check(ctx, "casti"); n != 5 {
		t.Fatalf("after reserve = %d", n)
	}
	err = svc.Reserve(ctx, "casti", 99, 2)
	if err == nil || !strings.Contains(err.Error(), "insufficient") {
		t.Fatalf("want insufficient error, got %v", err)
	}
	if n, err := svc.Check(ctx, "nope"); err != nil || n != 0 {
		t.Fatalf("unknown = %d, %v", n, err)
	}
	if d.Levels()["casti"] != 5 {
		t.Fatalf("levels = %v", d.Levels())
	}
}

func TestNonLoopbackForbidden(t *testing.T) {
	d := NewDummy(map[string]int{"casti": 1})
	for _, tc := range []struct{ method, path string }{{"GET", "/stock?item=casti"}, {"POST", "/reserve"}} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.RemoteAddr = "203.0.113.5:1234"
		rec := httptest.NewRecorder()
		d.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: code %d", tc.path, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", "/stock?item=casti", nil)
	req.RemoteAddr = "[::1]:99"
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("ipv6 loopback code %d", rec.Code)
	}
}

func TestLoadDummyYAML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.yaml")
	if err := os.WriteFile(p, []byte("casti: 3\nciment: 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := LoadDummy(p)
	if err != nil {
		t.Fatal(err)
	}
	if l := d.Levels(); l["casti"] != 3 || l["ciment"] != 7 {
		t.Fatalf("levels = %v", l)
	}
}
