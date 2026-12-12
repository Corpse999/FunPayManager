package funpay

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const testKey = "GOLDENKEY-secret-0123456789abcdef"

type recorded struct {
	Method string
	Path   string
	Query  url.Values
	Form   url.Values
	Header http.Header
	Cookie string
}

// fakeSite - httptest-сервер с маршрутизацией по пути и журналом запросов.
type fakeSite struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	reqs   []recorded
}

func newFakeSite(t *testing.T) *fakeSite {
	t.Helper()
	f := &fakeSite{t: t, routes: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Form: r.PostForm, Header: r.Header.Clone(), Cookie: r.Header.Get("Cookie")}
		f.mu.Lock()
		f.reqs = append(f.reqs, rec)
		h := f.routes[r.URL.Path]
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSite) handle(path string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[path] = h
}

// serveFile отдаёт фикстуру из testdata.
func (f *fakeSite) serveFile(path, file, contentType string) {
	data := fixture(f.t, file)
	f.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	})
}

func (f *fakeSite) requests(path string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.reqs {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *fakeSite) client(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{GoldenKey: testKey, BaseURL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// authedSite - сайт с работающей главной страницей (Init проходит).
func authedSite(t *testing.T) (*fakeSite, *Client) {
	f := newFakeSite(t)
	f.serveFile("/", "init_ok.html", "text/html; charset=utf-8")
	return f, f.client(t)
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func jsonString(s string) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }
