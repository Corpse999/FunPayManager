package accounts

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"funpay-manager/internal/vault"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "v.json")
	v, err := vault.Create(p, "password123")
	if err != nil {
		t.Fatal(err)
	}
	return New(v), p
}

func valid() Account {
	return Account{Name: "main", GoldenKey: "abcdef0123456789abcdef0123456789", UserAgent: "UA", Enabled: true}
}

func TestAddGetListDelete(t *testing.T) {
	s, p := newStore(t)
	a, err := s.Add(valid())
	if err != nil || a.ID == "" {
		t.Fatal(err)
	}
	got, err := s.Get(a.ID)
	if err != nil || got.GoldenKey != a.GoldenKey {
		t.Fatal(err)
	}
	l, _ := s.List()
	if len(l) != 1 || l[0].ID != a.ID {
		t.Fatalf("%v", l)
	}
	// персистентность
	v2, _ := vault.Open(p, "password123")
	if g, err := New(v2).Get(a.ID); err != nil || g.Name != "main" {
		t.Fatal(err)
	}
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Delete(a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestValidation(t *testing.T) {
	s, _ := newStore(t)
	bad := []func(*Account){
		func(a *Account) { a.GoldenKey = "" },
		func(a *Account) { a.GoldenKey = "ABCDEFGH12345" },
		func(a *Account) { a.GoldenKey = "abc def gh" },
		func(a *Account) { a.GoldenKey = strings.Repeat("a", 200) },
		func(a *Account) { a.Name = " " },
		func(a *Account) { a.Proxy = Proxy{Enabled: true, Type: "ftp", Host: "h", Port: 1} },
		func(a *Account) { a.Proxy = Proxy{Enabled: true, Type: "http", Host: "h", Port: 0} },
		func(a *Account) { a.Proxy = Proxy{Enabled: true, Type: "http", Host: "h", Port: 70000} },
		func(a *Account) { a.Proxy = Proxy{Enabled: true, Type: "http", Host: "", Port: 80} },
	}
	for i, f := range bad {
		a := valid()
		f(&a)
		if _, err := s.Add(a); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: want ErrInvalid, got %v", i, err)
		}
	}
}

func TestUpdateKeepsSecrets(t *testing.T) {
	s, _ := newStore(t)
	a := valid()
	a.Proxy = Proxy{Enabled: true, Type: "socks5", Host: "h.example", Port: 1080, Username: "u", Password: "pw"}
	a, _ = s.Add(a)
	upd := a
	upd.GoldenKey = ""
	upd.Proxy.Password = ""
	upd.Name = "renamed"
	if _, err := s.Update(upd); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Get(a.ID)
	if g.GoldenKey != a.GoldenKey || g.Proxy.Password != "pw" || g.Name != "renamed" {
		t.Fatalf("%v", g)
	}
	upd.GoldenKey = "newkey1234567890"
	upd.Proxy.Password = "new"
	if _, err := s.Update(upd); err != nil {
		t.Fatal(err)
	}
	g, _ = s.Get(a.ID)
	if g.GoldenKey != "newkey1234567890" || g.Proxy.Password != "new" {
		t.Fatalf("%v", g)
	}
	upd.ID = "11111111-1111-1111-1111-111111111111"
	if _, err := s.Update(upd); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestProxyURL(t *testing.T) {
	a := valid()
	if a.ProxyURL() != "" {
		t.Fatal("выключен")
	}
	a.Proxy = Proxy{Enabled: true, Type: "http", Host: "p.example", Port: 8080, Username: "us@er", Password: "p:w/d#?"}
	u, err := url.Parse(a.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.Host != "p.example:8080" || u.User.Username() != "us@er" || pw != "p:w/d#?" || u.Scheme != "http" {
		t.Fatalf("%s", a.ProxyURL())
	}
}

func TestMaskingAndPublic(t *testing.T) {
	a := valid()
	a.Proxy = Proxy{Enabled: true, Type: "http", Host: "h", Port: 1, Username: "u", Password: "SECRETPW"}
	for _, s := range []string{a.String(), a.GoString(), fmt.Sprintf("%v %+v %#v %s", a, a, a, a), fmt.Sprint(a.Proxy)} {
		if strings.Contains(s, a.GoldenKey) || strings.Contains(s, "SECRETPW") {
			t.Fatalf("утечка: %s", s)
		}
	}
	if !a.Public().HasProxyAuth {
		t.Fatal("HasProxyAuth")
	}
}

func TestUpdateProxyChangeRequiresPassword(t *testing.T) {
	s, _ := newStore(t)
	a := valid()
	a.Proxy = Proxy{Enabled: true, Type: "http", Host: "h.example", Port: 8080, Username: "u", Password: "pw"}
	a, _ = s.Add(a)
	for name, mod := range map[string]func(*Account){
		"host": func(x *Account) { x.Proxy.Host = "evil.example" },
		"port": func(x *Account) { x.Proxy.Port = 9 },
		"type": func(x *Account) { x.Proxy.Type = "socks5" },
		"user": func(x *Account) { x.Proxy.Username = "other" },
	} {
		u := a
		u.Proxy.Password = ""
		mod(&u)
		if _, err := s.Update(u); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
		u.Proxy.Password = "newpw"
		if _, err := s.Update(u); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		a.Proxy.Password = "pw"
		a, _ = s.Update(a)
	}
}

func TestUserAgentValidation(t *testing.T) {
	s, _ := newStore(t)
	for _, ua := range []string{"a\r\nX-Evil: 1", "a\nb", "a\x00b", "a\x7fb", strings.Repeat("a", 513)} {
		a := valid()
		a.UserAgent = ua
		if _, err := s.Add(a); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", ua, err)
		}
	}
}

func TestImportIdempotent(t *testing.T) {
	s, _ := newStore(t)
	a := valid()
	a.ID = "0b8f3c52-6f0e-4a44-9d0a-1c2d3e4f5a6b"
	got, created, err := s.Import(a)
	if err != nil || !created || got.ID != a.ID {
		t.Fatalf("%+v %v %v", got, created, err)
	}
	b := a
	b.Name = "other"
	b.GoldenKey = "zzzzzzzzzzzz"
	got, created, err = s.Import(b)
	if err != nil || created || got.Name != "main" || got.GoldenKey != a.GoldenKey {
		t.Fatalf("повтор должен вернуть существующий без изменений: %+v %v %v", got, created, err)
	}
	if l, _ := s.List(); len(l) != 1 {
		t.Fatalf("дубль: %+v", l)
	}
}

func TestImportRejectsBadID(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"", "x", "urn:uuid:0b8f3c52-6f0e-4a44-9d0a-1c2d3e4f5a6b", "{0b8f3c52-6f0e-4a44-9d0a-1c2d3e4f5a6b}", "0b8f3c526f0e4a449d0a1c2d3e4f5a6b", "../../etc/passwd"} {
		a := valid()
		a.ID = id
		if _, _, err := s.Import(a); !errors.Is(err, ErrInvalid) {
			t.Errorf("id %q: ожидалась ErrInvalid, получено %v", id, err)
		}
	}
	bad := valid()
	bad.ID = "0b8f3c52-6f0e-4a44-9d0a-1c2d3e4f5a6b"
	bad.GoldenKey = "!!"
	if _, _, err := s.Import(bad); err == nil {
		t.Error("остальная валидация должна работать")
	}
	if l, _ := s.List(); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
}
