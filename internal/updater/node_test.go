package updater

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func nodeUpdater(t *testing.T, current, body string, status int) (*Updater, *int) {
	t.Helper()
	hits := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/repos/"+Repo+"/releases" {
			t.Errorf("запрошен %s", r.URL.Path)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	return newUpdater(current, srv.URL, srv.URL, map[string]bool{host[:strings.LastIndex(host, ":")]: true}, srv.Client().Transport), &hits
}

func TestNodeVersions(t *testing.T) {
	rel := func(tag string, draft, pre bool) string {
		return fmt.Sprintf(`{"tag_name":%q,"draft":%v,"prerelease":%v,"published_at":"2027-01-02T00:00:00Z"}`, tag, draft, pre)
	}
	body := "[" + strings.Join([]string{
		rel("v0.2.3-beta", false, true), rel("v0.1.0", false, false), // без обновления из панели
		rel("v0.3.0", false, false), rel("v0.10.0", false, false), rel("v0.3.1-beta", false, false),
		rel("v0.4.0", true, false), rel("0.5.0", false, false), rel("v0.6.0+x", false, false), rel("latest", false, false),
	}, ",") + "]"
	u, hits := nodeUpdater(t, "0.3.1-beta", body, 200)
	got, err := u.NodeVersions(context.Background(), "0.3.1-beta")
	if err != nil {
		t.Fatal(err)
	}
	s := ""
	for _, v := range got {
		s += fmt.Sprintf("%s %s pre=%v above=%v\n", v.Version, v.Relation, v.Prerelease, v.AbovePanel)
	}
	if want := "0.10.0 newer pre=false above=true\n0.3.1-beta current pre=true above=false\n0.3.0 older pre=false above=false\n"; s != want {
		t.Fatalf("получено:\n%s", s)
	}
	// Нода из исходников: сравнивать не с чем. Список берётся из памяти.
	got, err = u.NodeVersions(context.Background(), "dev")
	if err != nil || len(got) != 3 || got[0].Relation != "" || *hits != 1 {
		t.Fatalf("%v %v, запросов %d", got, err, *hits)
	}
}

func TestNodeVersionsErrors(t *testing.T) {
	for _, c := range []struct {
		body   string
		status int
	}{{"{", 200}, {"", 403}, {"", 500}} {
		u, hits := nodeUpdater(t, "0.3.0", c.body, c.status)
		for range 2 { // ошибка не запоминается
			if _, err := u.NodeVersions(context.Background(), "0.3.0"); err == nil {
				t.Fatalf("%+v: нет ошибки", c)
			}
		}
		if *hits != 2 {
			t.Fatalf("запросов %d", *hits)
		}
	}
	u, _ := nodeUpdater(t, "0.3.0", "[]", 200)
	if got, err := u.NodeVersions(context.Background(), "0.3.0"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("пустой список: %v %v", got, err)
	}
}

// GitHub завис: пользователь видит понятный текст, а не context deadline exceeded.
func TestNodeVersionsTimeout(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	u := newUpdater("0.3.0", srv.URL, srv.URL, map[string]bool{host[:strings.LastIndex(host, ":")]: true}, srv.Client().Transport)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := u.NodeVersions(ctx, "0.3.0"); err == nil || !strings.Contains(err.Error(), "не ответил вовремя") {
		t.Fatalf("%v", err)
	}
}
