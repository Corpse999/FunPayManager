package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
	"funpay-manager/internal/vault"
)

// LegacyAccounts — аккаунты, оставшиеся в локальном хранилище (со старых версий).
func (p *Panel) LegacyAccounts() ([]accounts.Public, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	l, err := s.accs.List()
	if err != nil {
		return nil, wrapErr(err)
	}
	if l == nil {
		l = []accounts.Public{}
	}
	return l, nil
}

const vaultMigrationsKey = "migrations"

// pendingMigrations читает отметки «перенос начат»: accountID -> serverID.
func (s *session) pendingMigrations() (map[string]string, error) {
	m := map[string]string{}
	if err := s.vault.Get(vaultMigrationsKey, &m); err != nil && !errors.Is(err, vault.ErrNotFound) {
		return nil, err
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

// setPending ставит (serverID != "") или снимает отметку переноса. Под s.mmu.
func (s *session) setPending(accountID, serverID string) error {
	m, err := s.pendingMigrations()
	if err != nil {
		return err
	}
	if serverID == "" {
		if _, ok := m[accountID]; !ok {
			return nil
		}
		delete(m, accountID)
	} else {
		m[accountID] = serverID
	}
	return s.vault.Put(vaultMigrationsKey, m)
}

func (s *session) serverName(id string) (string, bool) {
	s.smu.Lock()
	defer s.smu.Unlock()
	if i := s.findLocked(id); i >= 0 {
		return s.records[i].Name, true
	}
	return "", false
}

// foundOnline возвращает названия онлайн-серверов (кроме except), в списке которых есть accountID.
func (s *session) foundOnline(ctx context.Context, accountID, except string) []string {
	var conns []*connector
	for _, c := range s.onlineConns() {
		if c.id != except {
			conns = append(conns, c)
		}
	}
	lists, _ := forEach(conns, func(c *connector) ([]accounts.Public, error) {
		var l []accounts.Public
		err := c.call(ctx, nodeapi.MAccountsList, nil, &l)
		return l, err
	})
	var names []string
	for i, l := range lists {
		for _, a := range l {
			if a.ID == accountID {
				names = append(names, conns[i].serverName())
				break
			}
		}
	}
	return names
}

// MigrateAccounts переносит локальные аккаунты (вместе с секретами) на сервер через accounts.import
// (идемпотентно по исходному ID). Перед вызовом в vault ставится отметка «перенос начат на сервер X»:
// пока локальная копия не удалена, повтор разрешён только на тот же сервер, иначе аккаунт мог бы
// оказаться на двух нодах. Ошибки по отдельным аккаунтам попадают в результат (без секретов).
func (p *Panel) MigrateAccounts(ctx context.Context, serverID string, ids []string) (MigrateResult, error) {
	s, err := p.need()
	if err != nil {
		return MigrateResult{}, err
	}
	c, err := p.serverConn(s, serverID)
	if err != nil {
		return MigrateResult{}, err
	}
	s.mmu.Lock()
	defer s.mmu.Unlock()
	res := MigrateResult{Errors: []string{}}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		acc, err := s.accs.Get(id)
		if err != nil {
			res.Errors = append(res.Errors, "Аккаунт не найден локально")
			continue
		}
		secrets := []string{acc.GoldenKey, acc.Proxy.Password, acc.Proxy.Username}
		label := "«" + acc.Name + "»: "
		pend, err := s.pendingMigrations()
		if err != nil {
			res.Errors = append(res.Errors, label+humanError(err, secrets...))
			continue
		}
		if other, ok := pend[id]; ok && other != serverID {
			if name, exists := s.serverName(other); exists {
				res.Errors = append(res.Errors, "Перенос «"+acc.Name+"» уже начат на сервер «"+name+
					"»: дождитесь, пока он будет в сети, и повторите перенос на него")
				continue
			}
			// Сервер, на который начинали перенос, удалён из панели: отметка недействительна, но аккаунт
			// мог успеть оказаться на другой ноде. Ответ ноды «этот аккаунт у меня есть» ничем не
			// подтверждён, поэтому локальную копию по нему не удаляем: удалить её можно только переносом
			// (accounts.import идемпотентен по ID). Если аккаунт есть на другом сервере, перенос сюда создал
			// бы вторую копию — отказываем и называем сервер, на который его нужно перенести.
			if names := s.foundOnline(ctx, id, serverID); len(names) > 0 {
				res.Errors = append(res.Errors, "«"+acc.Name+"» уже есть на сервере «"+strings.Join(names, "», «")+
					"»: перенесите аккаунт на него, тогда локальная копия будет удалена")
				continue
			}
		}
		if err := s.setPending(id, serverID); err != nil {
			res.Errors = append(res.Errors, label+humanError(err, secrets...))
			continue
		}
		in := AccountInput{ID: acc.ID, Name: acc.Name, GoldenKey: acc.GoldenKey, UserAgent: acc.UserAgent, Enabled: acc.Enabled,
			ProxyEnabled: acc.Proxy.Enabled, ProxyType: acc.Proxy.Type, ProxyHost: acc.Proxy.Host, ProxyPort: acc.Proxy.Port,
			ProxyUsername: acc.Proxy.Username, ProxyPassword: acc.Proxy.Password}
		var pub accounts.Public
		if err := c.call(ctx, nodeapi.MAccountsImport, in.core(), &pub); err != nil {
			res.Errors = append(res.Errors, label+redact(wrapRemote(err, secrets).Error(), secrets))
			var ae *appError
			if errors.As(err, &ae) {
				_ = s.setPending(id, "") // нода ответила отказом: аккаунт на ней не создан
			}
			if ctx != nil && ctx.Err() != nil {
				break
			}
			continue
		}
		if err := s.accs.Delete(id); err != nil {
			res.Errors = append(res.Errors, label+"перенесён на сервер, но не удалён локально: "+humanError(err, secrets...))
			res.Moved++
			continue
		}
		_ = s.setPending(id, "")
		res.Moved++
	}
	_ = c.refreshAccounts(ctx, false)
	return res, nil
}

// InstallPluginDir читает папку плагина и устанавливает её на сервер.
func (p *Panel) InstallPluginDir(ctx context.Context, serverID, dir string) (*plugins.PluginInfo, error) {
	if _, err := p.need(); err != nil {
		return nil, err
	}
	files, err := readPluginDir(dir)
	if err != nil {
		return nil, err
	}
	out := &plugins.PluginInfo{}
	if err := p.callServer(ctx, serverID, nodeapi.MPluginsInstall, nodeapi.PluginInstallParams{Files: files}, out); err != nil {
		return nil, err
	}
	return out, nil
}

const (
	maxPluginDepth   = 8   // сегментов в пути файла (как на ноде)
	maxPluginPathLen = 200 // байт в пути файла
)

var pluginSegmentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// checkPluginPath повторяет правила ноды заранее, чтобы пользователь увидел имя проблемного файла.
func checkPluginPath(rel string) error {
	bad := func(why string) error {
		return fmt.Errorf("Недопустимый путь файла «%s»: %s", rel, why)
	}
	if len(rel) > maxPluginPathLen {
		return bad("путь длиннее 200 байт")
	}
	segs := strings.Split(rel, "/")
	if len(segs) > maxPluginDepth {
		return bad("слишком глубокая вложенность (не более 8 уровней)")
	}
	for _, s := range segs {
		if !pluginSegmentRe.MatchString(s) || strings.Trim(s, ".") == "" || strings.HasSuffix(s, ".") {
			return bad("разрешены только латинские буквы, цифры и символы _ - . (до 100 символов в имени)")
		}
	}
	return nil
}

// readPluginDir обходит папку: симлинки и нерегулярные файлы — ошибка, скрытые каталоги (.git) пропускаются,
// лимиты проверяются по ходу чтения.
func readPluginDir(dir string) (map[string][]byte, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("Папка плагина не указана")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, errors.New("Некорректный путь к папке плагина")
	}
	fi, err := os.Lstat(root)
	if err != nil {
		return nil, errors.New("Папка плагина недоступна")
	}
	if !fi.IsDir() {
		return nil, errors.New("Выберите папку плагина, а не файл или ссылку")
	}
	files := map[string][]byte{}
	var total int64
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		typ := d.Type()
		if typ&fs.ModeSymlink != 0 {
			return fmt.Errorf("В папке плагина есть символическая ссылка: %s", rel)
		}
		if strings.HasPrefix(d.Name(), ".") { // скрытые файлы и каталоги (.git, .env) не передаются
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !typ.IsRegular() {
			return fmt.Errorf("В папке плагина есть нерегулярный файл: %s", rel)
		}
		if err := checkPluginPath(rel); err != nil {
			return err
		}
		if len(files) >= nodeapi.MaxPluginFiles {
			return fmt.Errorf("В плагине больше %d файлов", nodeapi.MaxPluginFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if total+info.Size() > nodeapi.MaxPluginBytes {
			return fmt.Errorf("Плагин больше %d МБ", nodeapi.MaxPluginBytes>>20)
		}
		b, err := readRegular(path, nodeapi.MaxPluginBytes-total)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		total += int64(len(b))
		files[rel] = b
		return nil
	})
	if walkErr != nil {
		var pe *fs.PathError
		if errors.As(walkErr, &pe) {
			return nil, errors.New("Не удалось прочитать папку плагина")
		}
		return nil, walkErr
	}
	if _, ok := files["manifest.json"]; !ok {
		return nil, errors.New("В корне папки плагина нет manifest.json")
	}
	return files, nil
}

// readRegular читает обычный файл не больше limit байт (проверка типа — по открытому дескриптору).
func readRegular(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("не удалось открыть файл")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("не обычный файл")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errors.New("не удалось прочитать файл")
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("плагин больше %d МБ", nodeapi.MaxPluginBytes>>20)
	}
	return b, nil
}
