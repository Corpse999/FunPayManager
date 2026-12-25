// Package vault реализует зашифрованное хранилище секретов на мастер-пароле
// (Argon2id + AES-256-GCM).
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	fileVersion    = 1
	MinPasswordLen = 8
	saltLen        = 16
	defTime        = 3
	defMemoryKiB   = 64 * 1024
	defThreads     = 4
	defKeyLen      = 32
	// Верхние границы параметров KDF из файла (защита от подмены файла с огромной памятью).
	maxMemoryKiB = 1024 * 1024
	maxTime      = 20
	maxThreads   = 64
)

var (
	ErrWrongPassword = errors.New("vault: неверный мастер-пароль")
	ErrCorrupted     = errors.New("vault: файл хранилища повреждён")
	ErrLocked        = errors.New("vault: хранилище заблокировано")
	ErrPasswordShort = errors.New("vault: пароль должен быть не короче 8 символов")
	ErrExists        = errors.New("vault: хранилище уже существует")
	ErrNotFound      = errors.New("vault: ключ не найден")
)

// KDFParams — параметры Argon2id, хранятся в файле.
type KDFParams struct {
	Time    uint32 `json:"time"`
	Memory  uint32 `json:"memory"` // KiB
	Threads uint8  `json:"threads"`
	KeyLen  uint32 `json:"key_len"`
}

type fileFormat struct {
	Version    int       `json:"version"`
	KDF        string    `json:"kdf"`
	Params     KDFParams `json:"kdf_params"`
	Salt       []byte    `json:"salt"`
	Nonce      []byte    `json:"nonce"`
	Ciphertext []byte    `json:"ciphertext"`
}

// Vault — открытое хранилище. Потокобезопасно.
type Vault struct {
	mu     sync.Mutex
	path   string
	key    []byte
	salt   []byte
	params KDFParams
	data   map[string]json.RawMessage
}

// Exists сообщает, существует ли файл хранилища.
func Exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func checkPassword(p string) error {
	if len(p) < MinPasswordLen {
		return ErrPasswordShort
	}
	return nil
}

func deriveKey(password string, salt []byte, p KDFParams) []byte {
	return argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, p.KeyLen)
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Create создаёт новое пустое хранилище. Существующий файл не перезаписывается.
func Create(path, password string) (*Vault, error) {
	if err := checkPassword(password); err != nil {
		return nil, err
	}
	if Exists(path) {
		return nil, ErrExists
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("vault: salt: %w", err)
	}
	params := KDFParams{Time: defTime, Memory: defMemoryKiB, Threads: defThreads, KeyLen: defKeyLen}
	v := &Vault{
		path:   path,
		salt:   salt,
		params: params,
		key:    deriveKey(password, salt, params),
		data:   map[string]json.RawMessage{},
	}
	if err := v.saveLocked(); err != nil {
		wipe(v.key)
		return nil, err
	}
	return v, nil
}

// Open открывает существующее хранилище.
func Open(path, password string) (*Vault, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupted, err)
	}
	if f.Version != fileVersion || f.KDF != "argon2id" {
		return nil, fmt.Errorf("%w: неподдерживаемая версия или KDF", ErrCorrupted)
	}
	p := f.Params
	if p.Time < 1 || p.Time > maxTime || p.Memory < 8 || p.Memory > maxMemoryKiB ||
		p.Threads < 1 || p.Threads > maxThreads || p.KeyLen != 32 || len(f.Salt) < saltLen ||
		len(f.Nonce) != 12 || len(f.Ciphertext) < 16 {
		return nil, fmt.Errorf("%w: некорректные параметры", ErrCorrupted)
	}
	key := deriveKey(password, f.Salt, p)
	plain, err := decrypt(key, f.Nonce, f.Ciphertext)
	if err != nil {
		wipe(key)
		// GCM не отличает неверный ключ от порчи шифртекста; считаем это неверным паролем.
		return nil, ErrWrongPassword
	}
	data := map[string]json.RawMessage{}
	err = json.Unmarshal(plain, &data)
	wipe(plain)
	if err != nil || data == nil {
		wipe(key)
		return nil, fmt.Errorf("%w: содержимое", ErrCorrupted)
	}
	return &Vault{path: path, key: key, salt: f.Salt, params: p, data: data}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func decrypt(key, nonce, ct []byte) ([]byte, error) {
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return g.Open(nil, nonce, ct, nil)
}

// Get десериализует значение ключа в dst. Нет ключа — ErrNotFound.
func (v *Vault) Get(key string, dst any) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	raw, ok := v.data[key]
	if !ok {
		return ErrNotFound
	}
	return json.Unmarshal(raw, dst)
}

// Put записывает значение и сразу сохраняет файл.
func (v *Vault) Put(key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	old, had := v.data[key]
	v.data[key] = b
	if err := v.saveLocked(); err != nil {
		if had {
			v.data[key] = old
		} else {
			delete(v.data, key)
		}
		return err
	}
	return nil
}

// Delete удаляет ключ и сохраняет файл.
func (v *Vault) Delete(key string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	old, had := v.data[key]
	if !had {
		return nil
	}
	delete(v.data, key)
	if err := v.saveLocked(); err != nil {
		v.data[key] = old
		return err
	}
	return nil
}

// ChangePassword меняет мастер-пароль (новая соль, новый ключ).
func (v *Vault) ChangePassword(oldPassword, newPassword string) error {
	if err := checkPassword(newPassword); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	oldKey := deriveKey(oldPassword, v.salt, v.params)
	ok := constEq(oldKey, v.key)
	wipe(oldKey)
	if !ok {
		return ErrWrongPassword
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	params := KDFParams{Time: defTime, Memory: defMemoryKiB, Threads: defThreads, KeyLen: defKeyLen}
	prevKey, prevSalt, prevParams := v.key, v.salt, v.params
	v.key, v.salt, v.params = deriveKey(newPassword, salt, params), salt, params
	if err := v.saveLocked(); err != nil {
		wipe(v.key)
		v.key, v.salt, v.params = prevKey, prevSalt, prevParams
		return err
	}
	wipe(prevKey)
	return nil
}

// CheckPassword сверяет мастер-пароль с ключом открытого хранилища, ничего не меняя.
func (v *Vault) CheckPassword(password string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	key := deriveKey(password, v.salt, v.params)
	defer wipe(key)
	if !constEq(key, v.key) {
		return ErrWrongPassword
	}
	return nil
}

func constEq(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var d byte
	for i := range a {
		d |= a[i] ^ b[i]
	}
	return d == 0
}

// Lock затирает ключ в памяти; дальнейшие операции вернут ErrLocked.
func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	wipe(v.key)
	v.key = nil
	v.data = map[string]json.RawMessage{}
}

// saveLocked шифрует и атомарно записывает файл. Вызывать под v.mu.
func (v *Vault) saveLocked() error {
	plain, err := json.Marshal(v.data)
	if err != nil {
		return err
	}
	defer wipe(plain)
	g, err := newGCM(v.key)
	if err != nil {
		return err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	f := fileFormat{
		Version: fileVersion, KDF: "argon2id", Params: v.params,
		Salt: v.salt, Nonce: nonce, Ciphertext: g.Seal(nil, nonce, plain, nil),
	}
	out, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return atomicWrite(v.path, out)
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".vault-*.tmp") // CreateTemp создаёт с правами 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
