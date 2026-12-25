package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCreateOpenRoundtrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	if Exists(p) {
		t.Fatal("не должно существовать")
	}
	v, err := Create(p, "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put("k", map[string]string{"a": "secret-value"}); err != nil {
		t.Fatal(err)
	}
	if !Exists(p) {
		t.Fatal("файл должен существовать")
	}
	raw, _ := os.ReadFile(p)
	if strings.Contains(string(raw), "secret-value") {
		t.Fatal("открытый текст в файле")
	}
	v2, err := Open(p, "password123")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := v2.Get("k", &got); err != nil || got["a"] != "secret-value" {
		t.Fatalf("get: %v %v", got, err)
	}
	if err := v2.Get("nope", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestCreateExistingAndShortPassword(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	if _, err := Create(p, ""); !errors.Is(err, ErrPasswordShort) {
		t.Fatalf("got %v", err)
	}
	if _, err := Create(p, "short"); !errors.Is(err, ErrPasswordShort) {
		t.Fatalf("got %v", err)
	}
	if _, err := Create(p, "password123"); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(p, "password123"); !errors.Is(err, ErrExists) {
		t.Fatalf("got %v", err)
	}
}

func TestWrongPasswordAndCorruption(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	if _, err := Create(p, "password123"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, "wrongpass1"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("got %v", err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, "password123"); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("got %v", err)
	}
	// Подмена параметров KDF на недопустимые.
	p2 := filepath.Join(t.TempDir(), "v2.json")
	if _, err := Create(p2, "password123"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p2)
	var f fileFormat
	_ = json.Unmarshal(raw, &f)
	f.Params.Memory = 1 << 30
	raw, _ = json.Marshal(f)
	_ = os.WriteFile(p2, raw, 0o600)
	if _, err := Open(p2, "password123"); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("got %v", err)
	}
}

func TestNonceChangesAndLayout(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	v, _ := Create(p, "password123")
	read := func() fileFormat {
		raw, _ := os.ReadFile(p)
		var f fileFormat
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	a := read()
	_ = v.Put("x", 1)
	b := read()
	if string(a.Nonce) == string(b.Nonce) {
		t.Fatal("nonce не изменился")
	}
	if b.Params.Time != 3 || b.Params.Memory != 64*1024 || b.Params.Threads != 4 || b.Params.KeyLen != 32 || len(b.Salt) < 16 {
		t.Fatalf("параметры: %+v", b.Params)
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Fatalf("остались временные файлы: %v", ents)
	}
}

func TestChangePasswordAndLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	v, _ := Create(p, "password123")
	_ = v.Put("k", "v")
	if err := v.ChangePassword("badbadbad", "newpassword1"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("got %v", err)
	}
	if err := v.ChangePassword("password123", "short"); !errors.Is(err, ErrPasswordShort) {
		t.Fatalf("got %v", err)
	}
	if err := v.ChangePassword("password123", "newpassword1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, "password123"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("старый пароль должен не работать: %v", err)
	}
	v2, err := Open(p, "newpassword1")
	if err != nil {
		t.Fatal(err)
	}
	var s string
	if err := v2.Get("k", &s); err != nil || s != "v" {
		t.Fatal(err, s)
	}
	v2.Lock()
	if err := v2.Get("k", &s); !errors.Is(err, ErrLocked) {
		t.Fatalf("got %v", err)
	}
	if err := v2.Put("k", 1); !errors.Is(err, ErrLocked) {
		t.Fatalf("got %v", err)
	}
}

func TestConcurrentPut(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.json")
	v, _ := Create(p, "password123")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = v.Put(string(rune('a'+i)), i)
		}(i)
	}
	wg.Wait()
	v2, err := Open(p, "password123")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := v2.Get("h", &n); err != nil || n != 7 {
		t.Fatal(err, n)
	}
}

func TestCheckPassword(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "v.json"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.CheckPassword("password123"); err != nil {
		t.Fatalf("верный пароль: %v", err)
	}
	if err := v.CheckPassword("password124"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("неверный пароль: %v", err)
	}
	if err := v.Put("k", 1); err != nil {
		t.Fatalf("после проверки хранилище должно остаться открытым: %v", err)
	}
	v.Lock()
	if err := v.CheckPassword("password123"); !errors.Is(err, ErrLocked) {
		t.Fatalf("закрытое хранилище: %v", err)
	}
}
