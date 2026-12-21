package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeRelease struct {
	tag      string
	exe      []byte
	sums     string // пустая — посчитать по exe
	noSums   bool
	noExe    bool
	redirect string // если задан, exe отдаётся редиректом на этот адрес
	size     int    // размер exe в ответе API; 0 — фактический
}

func newTestUpdater(t *testing.T, current string, rel *fakeRelease) (*Updater, *int32) {
	t.Helper()
	var downloads int32
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	version := strings.TrimPrefix(rel.tag, "v")
	asset := assetName(version)
	mux.HandleFunc("/repos/"+Repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		assets := []string{}
		if !rel.noExe {
			size := rel.size
			if size == 0 {
				size = len(rel.exe)
			}
			assets = append(assets, fmt.Sprintf(`{"name":%q,"size":%d}`, asset, size))
		}
		if !rel.noSums {
			assets = append(assets, `{"name":"SHA256SUMS","size":100}`)
		}
		fmt.Fprintf(w, `{"tag_name":%q,"draft":false,"prerelease":false,"published_at":"2026-12-20T22:02:35Z","assets":[%s]}`,
			rel.tag, strings.Join(assets, ","))
	})
	mux.HandleFunc("/"+Repo+"/releases/download/"+rel.tag+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		s := rel.sums
		if s == "" {
			h := sha256.Sum256(rel.exe)
			s = "1111111111111111111111111111111111111111111111111111111111111111  docker-compose.yml\n" +
				hex.EncodeToString(h[:]) + "  " + asset + "\n"
		}
		fmt.Fprint(w, s)
	})
	mux.HandleFunc("/"+Repo+"/releases/download/"+rel.tag+"/"+asset, func(w http.ResponseWriter, r *http.Request) {
		if rel.redirect != "" {
			http.Redirect(w, r, rel.redirect, http.StatusFound)
			return
		}
		atomic.AddInt32(&downloads, 1)
		w.Write(rel.exe)
	})
	host := strings.TrimPrefix(srv.URL, "https://")
	hn := host[:strings.LastIndex(host, ":")]
	u := newUpdater(current, srv.URL, srv.URL, map[string]bool{hn: true}, srv.Client().Transport)
	u.Supported = true
	u.ExePath = filepath.Join(t.TempDir(), "FunpayManager.exe")
	if err := os.WriteFile(u.ExePath, []byte("MZ old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return u, &downloads
}

func TestCompareVersions(t *testing.T) {
	order := []string{"0.1.0", "0.1.1", "0.2.0-alpha", "0.2.0-alpha.1", "0.2.0-alpha.beta", "0.2.0-beta.2", "0.2.0-beta.11", "0.2.0-rc.1", "0.2.0", "0.10.0", "1.0.0"}
	for i := range order {
		for j := range order {
			a, ok1 := parseVersion(order[i])
			b, ok2 := parseVersion(order[j])
			if !ok1 || !ok2 {
				t.Fatalf("не разобрано: %s / %s", order[i], order[j])
			}
			if got, want := compareVersions(a, b), cmpInt(i, j); got != want {
				t.Errorf("compare(%s, %s) = %d, ожидалось %d", order[i], order[j], got, want)
			}
		}
	}
	for _, bad := range []string{"dev", "", "1.2", "01.2.3", "1.2.3-", "1.2.3+build", "v1.2.3.4", "1.2.3-a..b"} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("parseVersion(%q) должна отказать", bad)
		}
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	u, _ := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ new")})
	in, err := u.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !in.HasUpdate || !in.CanInstall || in.Latest != "0.2.1" || in.Current != "0.1.1" {
		t.Fatalf("неожиданно: %+v", in)
	}
	if got := u.ReleasePage(); got != "https://github.com/"+Repo+"/releases/tag/v0.2.1" {
		t.Fatalf("страница релиза: %s", got)
	}

	u, _ = newTestUpdater(t, "0.2.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ")})
	if in, _ := u.Check(ctx); in.HasUpdate || in.CanInstall {
		t.Fatalf("та же версия не должна предлагаться: %+v", in)
	}
	u, _ = newTestUpdater(t, "dev", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ")})
	if in, _ := u.Check(ctx); in.HasUpdate || in.CanInstall || in.Latest != "0.2.1" {
		t.Fatalf("dev-сборка: %+v", in)
	}
	u, _ = newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ"), noSums: true})
	if in, _ := u.Check(ctx); !in.HasUpdate || in.CanInstall || in.Reason == "" {
		t.Fatalf("без SHA256SUMS установка невозможна: %+v", in)
	}
	u, _ = newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ")})
	u.Supported = false
	if in, _ := u.Check(ctx); !in.HasUpdate || in.CanInstall {
		t.Fatalf("неподдерживаемая платформа: %+v", in)
	}
}

func TestInstall(t *testing.T) {
	newExe := []byte("MZ new version")
	u, _ := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: newExe})
	var last Progress
	if _, err := u.Install(context.Background(), func(p Progress) { last = p }); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(u.ExePath); string(b) != string(newExe) {
		t.Fatalf("exe не заменён: %q", b)
	}
	if b, _ := os.ReadFile(u.ExePath + ".old"); string(b) != "MZ old" {
		t.Fatalf("старый exe: %q", b)
	}
	if last.Done != int64(len(newExe)) || last.Total != int64(len(newExe)) {
		t.Fatalf("прогресс: %+v", last)
	}
	u.Cleanup()
	if _, err := os.Stat(u.ExePath + ".old"); !os.IsNotExist(err) {
		t.Fatalf(".old не удалён: %v", err)
	}
}

func assertUntouched(t *testing.T, u *Updater) {
	t.Helper()
	if b, _ := os.ReadFile(u.ExePath); string(b) != "MZ old" {
		t.Fatalf("exe изменён: %q", b)
	}
	ents, _ := os.ReadDir(filepath.Dir(u.ExePath))
	if len(ents) != 1 {
		names := []string{}
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("остались лишние файлы: %v", names)
	}
}

func TestInstallRejects(t *testing.T) {
	ctx := context.Background()
	cases := map[string]*fakeRelease{
		"bad hash":   {tag: "v0.2.1", exe: []byte("MZ new"), sums: strings.Repeat("ab", 32) + "  FunpayManager-0.2.1-windows-amd64.exe\n"},
		"no entry":   {tag: "v0.2.1", exe: []byte("MZ new"), sums: strings.Repeat("ab", 32) + "  other.exe\n"},
		"not PE":     {tag: "v0.2.1", exe: []byte("<html>")},
		"conflict":   {tag: "v0.2.1", exe: []byte("MZ new"), sums: strings.Repeat("ab", 32) + "  FunpayManager-0.2.1-windows-amd64.exe\n" + strings.Repeat("cd", 32) + " *FunpayManager-0.2.1-windows-amd64.exe\n"},
		"no update":  {tag: "v0.1.1", exe: []byte("MZ new")},
		"bad redir":  {tag: "v0.2.1", exe: []byte("MZ new"), redirect: "https://evil.example/x.exe"},
		"http redir": {tag: "v0.2.1", exe: []byte("MZ new"), redirect: "http://127.0.0.1/x.exe"},
	}
	for name, rel := range cases {
		t.Run(name, func(t *testing.T) {
			u, _ := newTestUpdater(t, "0.1.1", rel)
			if _, err := u.Install(ctx, nil); err == nil {
				t.Fatal("ожидалась ошибка")
			}
			assertUntouched(t, u)
		})
	}

	t.Run("dev build", func(t *testing.T) {
		u, dl := newTestUpdater(t, "dev", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ new")})
		if _, err := u.Install(ctx, nil); err == nil {
			t.Fatal("dev-сборка не должна обновляться")
		}
		if *dl != 0 {
			t.Fatal("dev-сборка скачала exe")
		}
		assertUntouched(t, u)
	})

	t.Run("busy", func(t *testing.T) {
		u, _ := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ new")})
		u.busy.Lock()
		defer u.busy.Unlock()
		if _, err := u.Install(ctx, nil); err != ErrBusy {
			t.Fatalf("ожидалась ErrBusy, получено %v", err)
		}
	})
}

func TestRequestsOnlyToAllowedHosts(t *testing.T) {
	u := New()
	for _, raw := range []string{"http://github.com/x", "https://evil.example/x", "https://github.com.evil.example/x"} {
		req := &http.Request{URL: mustURL(t, raw)}
		if err := u.checkURL(req); err == nil {
			t.Errorf("адрес %s должен быть запрещён", raw)
		}
	}
	for _, raw := range []string{"https://api.github.com/repos", "https://release-assets.githubusercontent.com/x"} {
		if err := u.checkURL(&http.Request{URL: mustURL(t, raw)}); err != nil {
			t.Errorf("адрес %s должен быть разрешён: %v", raw, err)
		}
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestInstallRollbackOnRenameFailure(t *testing.T) {
	u, _ := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ new")})
	orig := rename
	t.Cleanup(func() { rename = orig })
	calls := 0
	rename = func(from, to string) error {
		calls++
		if calls == 2 { // новый файл на место exe
			return &os.PathError{Op: "rename", Path: to, Err: os.ErrPermission}
		}
		return orig(from, to)
	}
	if _, err := u.Install(context.Background(), nil); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if calls != 3 {
		t.Fatalf("ожидался откат (3 переименования), было %d", calls)
	}
	assertUntouched(t, u)
}

func TestInstallShortDownload(t *testing.T) {
	// API сообщает один размер, а отдаётся меньше (хеш при этом совпадает с отданным).
	u, _ := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ ne"), size: 6})
	if _, err := u.Install(context.Background(), nil); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	assertUntouched(t, u)
}

func TestInstalledRequiresRestart(t *testing.T) {
	u, dl := newTestUpdater(t, "0.1.1", &fakeRelease{tag: "v0.2.1", exe: []byte("MZ new")})
	ctx := context.Background()
	if _, err := u.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	in, err := u.Check(ctx)
	if err != nil || !in.Installed || in.CanInstall {
		t.Fatalf("после установки: %+v, %v", in, err)
	}
	if _, err := u.Install(ctx, nil); err == nil {
		t.Fatal("повторная установка до перезапуска должна отказать")
	}
	u.apiBase = "https://127.0.0.1:1" // сеть недоступна: статус «установлено» всё равно известен
	if in, err := u.Check(ctx); err != nil || !in.Installed || in.Latest != "0.2.1" {
		t.Fatalf("без сети после установки: %+v, %v", in, err)
	}
	if *dl != 1 {
		t.Fatalf("exe скачан %d раз", *dl)
	}
}
