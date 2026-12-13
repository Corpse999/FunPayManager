// Package plugins — система JS-плагинов на goja с правами, объявленными в manifest.json.
package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	PermEvents  = "events"
	PermActions = "actions"
	PermUI      = "ui"
	PermStorage = "storage"
	PermNet     = "net"
	PermFS      = "fs"

	maxManifestSize = 64 * 1024
	maxMainSize     = 2 * 1024 * 1024
)

var (
	allPerms   = map[string]bool{PermEvents: true, PermActions: true, PermUI: true, PermStorage: true, PermNet: true, PermFS: true}
	idRe       = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	settingRe  = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	hostRe     = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	orderIDRe  = regexp.MustCompile(`^[A-Za-z0-9]{6,12}$`) // номер заказа FunPay без «#»
	settingTyp = map[string]bool{"string": true, "number": true, "bool": true, "select": true, "textarea": true, "secret": true}
)

// SettingOption — вариант для поля типа select (в manifest допускается строка или {value,label}).
type SettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func (o *SettingOption) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		o.Value, o.Label = s, s
		return nil
	}
	type plain SettingOption
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*o = SettingOption(p)
	if o.Label == "" {
		o.Label = o.Value
	}
	return nil
}

// SettingField — описание одного поля настроек.
type SettingField struct {
	Key     string          `json:"key"`
	Label   string          `json:"label"`
	Type    string          `json:"type"`
	Default any             `json:"default,omitempty"`
	Options []SettingOption `json:"options,omitempty"`
	// Group — необязательное имя вкладки в окне настроек; поля без группы попадают в «Основное».
	Group string `json:"group,omitempty"`
}

type Manifest struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Author      string         `json:"author"`
	Description string         `json:"description"`
	Main        string         `json:"main"`
	Permissions []string       `json:"permissions"`
	NetHosts    []string       `json:"net_hosts"`
	Settings    []SettingField `json:"settings"`
}

func (m *Manifest) Has(perm string) bool {
	for _, p := range m.Permissions {
		if p == perm {
			return true
		}
	}
	return false
}

// loadManifest читает и проверяет <dir>/<folder>/manifest.json.
func loadManifest(dir, folder string) (Manifest, error) {
	var m Manifest
	if !idRe.MatchString(folder) {
		return m, fmt.Errorf("недопустимое имя папки плагина %q", folder)
	}
	if fi, err := os.Lstat(filepath.Join(dir, folder)); err != nil || !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return m, errors.New("папка плагина должна быть обычной папкой (не симлинк/junction)")
	}
	p := filepath.Join(dir, folder, "manifest.json")
	st, err := os.Stat(p)
	if err != nil {
		return m, errors.New("manifest.json не найден или недоступен")
	}
	if st.Size() > maxManifestSize {
		return m, errors.New("manifest.json слишком большой")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return m, fmt.Errorf("manifest.json: %w", err)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("manifest.json: %w", err)
	}
	if err := m.validate(folder); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func (m *Manifest) validate(folder string) error {
	if !idRe.MatchString(m.ID) {
		return fmt.Errorf("id %q: допустимы a-z 0-9 - _ (1..64)", m.ID)
	}
	if m.ID != folder {
		return fmt.Errorf("id %q не совпадает с именем папки %q", m.ID, folder)
	}
	if strings.TrimSpace(m.Name) == "" || len(m.Name) > 100 {
		return errors.New("name обязателен (до 100 символов)")
	}
	if strings.TrimSpace(m.Version) == "" || len(m.Version) > 32 {
		return errors.New("version обязателен (до 32 символов)")
	}
	if len(m.Author) > 100 || len(m.Description) > 2000 {
		return errors.New("author/description слишком длинные")
	}
	seen := map[string]bool{}
	for _, p := range m.Permissions {
		if !allPerms[p] {
			return fmt.Errorf("неизвестное право %q", p)
		}
		if seen[p] {
			return fmt.Errorf("право %q указано дважды", p)
		}
		seen[p] = true
	}
	if m.Main == "" {
		m.Main = "main.js"
	}
	main := strings.ReplaceAll(m.Main, "\\", "/")
	if strings.ContainsAny(main, ":\x00") || strings.HasPrefix(main, "/") || path.Clean(main) != main ||
		main == ".." || strings.HasPrefix(main, "../") || !strings.HasSuffix(main, ".js") {
		return fmt.Errorf("main %q: нужен относительный путь к .js внутри папки плагина", m.Main)
	}
	m.Main = main
	if m.Has(PermNet) {
		if len(m.NetHosts) == 0 {
			return errors.New("для права net обязателен net_hosts")
		}
	}
	if len(m.NetHosts) > 50 {
		return errors.New("слишком много net_hosts")
	}
	for i, h := range m.NetHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		m.NetHosts[i] = h
		if _, _, err := splitHostEntry(h); err != nil {
			return fmt.Errorf("net_hosts %q: %w", h, err)
		}
	}
	if len(m.Settings) > 50 {
		return errors.New("слишком много настроек")
	}
	keys := map[string]bool{}
	for i := range m.Settings {
		s := &m.Settings[i]
		if !settingRe.MatchString(s.Key) {
			return fmt.Errorf("settings: некорректный key %q", s.Key)
		}
		if keys[s.Key] {
			return fmt.Errorf("settings: дубликат key %q", s.Key)
		}
		keys[s.Key] = true
		if !settingTyp[s.Type] {
			return fmt.Errorf("settings[%s]: неизвестный type %q", s.Key, s.Type)
		}
		s.Group = strings.TrimSpace(s.Group)
		if utf8.RuneCountInString(s.Group) > 40 {
			return fmt.Errorf("settings[%s]: group длиннее 40 символов", s.Key)
		}
		if s.Type == "select" && len(s.Options) == 0 {
			return fmt.Errorf("settings[%s]: у select нужны options", s.Key)
		}
		if s.Default != nil {
			if _, err := coerceSetting(*s, s.Default); err != nil {
				return fmt.Errorf("settings[%s]: default: %w", s.Key, err)
			}
		}
	}
	return nil
}

// splitHostEntry разбирает запись net_hosts: "host", "host:port" или "*.domain[:port]".
func splitHostEntry(e string) (host, port string, err error) {
	if strings.ContainsAny(e, "/@?# \\") || strings.Count(e, ":") > 1 {
		return "", "", errors.New("ожидается host, host:port или *.domain")
	}
	host = e
	if i := strings.IndexByte(e, ':'); i >= 0 {
		host, port = e[:i], e[i+1:]
		n := 0
		for _, c := range port {
			if c < '0' || c > '9' {
				return "", "", errors.New("некорректный порт")
			}
			n = n*10 + int(c-'0')
			if n > 65535 {
				return "", "", errors.New("некорректный порт")
			}
		}
		if port == "" || n == 0 {
			return "", "", errors.New("некорректный порт")
		}
	}
	if host == "*" || !hostRe.MatchString(host) || strings.Contains(host, "..") {
		return "", "", errors.New("некорректный хост")
	}
	return host, port, nil
}

// coerceSetting приводит значение к типу поля или возвращает ошибку.
func coerceSetting(f SettingField, v any) (any, error) {
	switch f.Type {
	case "string", "textarea", "secret":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("ожидалась строка")
		}
		if len(s) > 10000 {
			return nil, errors.New("слишком длинное значение")
		}
		// короткий секрет не вырезается из журнала и ошибок (см. minSecretLen), поэтому не принимается
		if f.Type == "secret" && s != "" && len(s) < minSecretLen {
			return nil, fmt.Errorf("секрет слишком короткий: нужно не меньше %d байт", minSecretLen)
		}
		return s, nil
	case "number":
		switch n := v.(type) {
		case float64:
			return n, nil
		case int:
			return float64(n), nil
		case int64:
			return float64(n), nil
		}
		return nil, errors.New("ожидалось число")
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return nil, errors.New("ожидался bool")
		}
		return b, nil
	case "select":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("ожидалась строка")
		}
		for _, o := range f.Options {
			if o.Value == s {
				return s, nil
			}
		}
		return nil, errors.New("значение не из options")
	}
	return nil, errors.New("неизвестный тип")
}

func validOrderID(s string) bool { return orderIDRe.MatchString(s) }
