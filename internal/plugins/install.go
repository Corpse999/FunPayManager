package plugins

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Пределы установки плагина по сети (совпадают с nodeapi.MaxPluginFiles/MaxPluginBytes).
const (
	MaxInstallFiles = 200
	MaxInstallBytes = 5 << 20

	maxInstallDepth   = 8   // сегментов в пути файла
	maxInstallPathLen = 200 // байт в пути файла
	maxSegmentLen     = 100
	stagingDirName    = ".plugin-staging"
	dataDirName       = "data" // папка данных плагина (fpm.fs): переживает обновление
	installingText    = "плагин обновляется, повторите позже"
)

var segmentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// checkInstallPath проверяет путь файла плагина: относительный, со «/», безопасные сегменты.
func checkInstallPath(p string) error {
	if p == "" || len(p) > maxInstallPathLen {
		return fmt.Errorf("недопустимый путь файла (длина %d)", len(p))
	}
	segs := strings.Split(p, "/")
	if len(segs) > maxInstallDepth {
		return fmt.Errorf("путь %q слишком глубокий", p)
	}
	for _, s := range segs {
		if !segmentRe.MatchString(s) || strings.Trim(s, ".") == "" || strings.HasSuffix(s, ".") || isReservedName(s) {
			return fmt.Errorf("недопустимый путь файла %q: разрешены латинские буквы, цифры и символы _ - . в именах без «..» и пустых сегментов", p)
		}
	}
	return nil
}

func randHex() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (m *Manager) stagingRoot() string { return filepath.Join(filepath.Dir(m.dir), stagingDirName) }

// writeStaged записывает файлы плагина в root (новая пустая папка), только обычные файлы с правами 0o600.
func writeStaged(root string, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		full := filepath.Join(root, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return fmt.Errorf("путь %q: %w", n, err)
		}
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("файл %q: %w", n, err)
		}
		_, werr := f.Write(files[n])
		cerr := f.Close()
		if werr != nil || cerr != nil {
			return fmt.Errorf("запись файла %q: %w", n, errors.Join(werr, cerr))
		}
	}
	return nil
}

// Install устанавливает (или заменяет) плагин из набора файлов: относительный путь со «/» → содержимое.
// id берётся из manifest.json. Права, утверждённые пользователем, сохраняются только если
// отпечаток прав и автор не изменились (иначе плагин потребует повторного включения).
func (m *Manager) Install(files map[string][]byte) (PluginInfo, error) {
	if len(files) == 0 {
		return PluginInfo{}, errors.New("нет файлов плагина")
	}
	if len(files) > MaxInstallFiles {
		return PluginInfo{}, fmt.Errorf("слишком много файлов: %d (максимум %d)", len(files), MaxInstallFiles)
	}
	var total int
	for p, b := range files {
		if err := checkInstallPath(p); err != nil {
			return PluginInfo{}, err
		}
		if p == dataDirName || strings.HasPrefix(p, dataDirName+"/") {
			return PluginInfo{}, fmt.Errorf("папка %s/ зарезервирована под данные плагина и не принимается", dataDirName)
		}
		total += len(b)
		if total > MaxInstallBytes {
			return PluginInfo{}, fmt.Errorf("плагин слишком большой (максимум %d МБ)", MaxInstallBytes>>20)
		}
	}
	raw, ok := files["manifest.json"]
	if !ok {
		return PluginInfo{}, errors.New("в корне плагина обязателен manifest.json")
	}
	if len(raw) > maxManifestSize {
		return PluginInfo{}, errors.New("manifest.json слишком большой")
	}
	var head struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return PluginInfo{}, fmt.Errorf("manifest.json: %w", err)
	}
	id := head.ID
	if !idRe.MatchString(id) {
		return PluginInfo{}, fmt.Errorf("id %q: допустимы a-z 0-9 - _ (1..64)", id)
	}

	m.installMu.Lock()
	defer m.installMu.Unlock()

	// подготовка вне каталога плагинов: сканер не увидит недописанную папку
	stRoot := m.stagingRoot()
	_ = os.RemoveAll(stRoot) // хвосты прерванных установок (под installMu других установок нет)
	if err := os.MkdirAll(stRoot, 0o700); err != nil {
		return PluginInfo{}, fmt.Errorf("каталог подготовки: %w", err)
	}
	defer os.RemoveAll(stRoot)
	tag, err := randHex()
	if err != nil {
		return PluginInfo{}, err
	}
	stage := filepath.Join(stRoot, tag)
	newDir := filepath.Join(stage, id)
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		return PluginInfo{}, err
	}
	if err := writeStaged(newDir, files); err != nil {
		return PluginInfo{}, err
	}
	man, err := loadManifest(stage, id)
	if err != nil {
		return PluginInfo{}, err
	}
	if _, ok := files[man.Main]; !ok {
		return PluginInfo{}, fmt.Errorf("файл main %q не найден среди файлов плагина", man.Main)
	}
	if len(files[man.Main]) > maxMainSize {
		return PluginInfo{}, errors.New("main слишком большой")
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return PluginInfo{}, err
	}

	// автор сменился — данные прежнего плагина с этим id новому не достаются
	authorChanged := false
	if old, err := loadManifest(m.dir, id); err == nil && old.Author != man.Author {
		authorChanged = true
	}

	// 1. закрыть запись: Scan её не трогает, старый процесс останавливаем вне m.mu
	p, err := m.beginReplace(id)
	if err != nil {
		return PluginInfo{}, err
	}
	if p != nil {
		p.stop()
	}

	// 2. подмена папки под m.mu: Scan/Reload не увидят промежуточное состояние
	target := filepath.Join(m.dir, id)
	backup := filepath.Join(stage, "old")
	m.mu.Lock()
	if m.closed {
		m.restoreLocked(id)
		m.mu.Unlock()
		return PluginInfo{}, errClosed
	}
	hadOld := false
	moved := false // data/ перенесена из старой папки в новую
	oldData, newData := filepath.Join(target, dataDirName), filepath.Join(newDir, dataDirName)
	if _, err := os.Lstat(target); err == nil {
		hadOld = true
		if fi, err := os.Lstat(oldData); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 && !authorChanged {
			if err := os.Rename(oldData, newData); err != nil {
				start := m.restoreLocked(id)
				m.mu.Unlock()
				m.startAfterRestore(start)
				return PluginInfo{}, fmt.Errorf("не удалось сохранить данные плагина: %w", err)
			}
			moved = true
		}
		if err := os.Rename(target, backup); err != nil {
			if moved {
				_ = os.Rename(newData, oldData)
			}
			start := m.restoreLocked(id)
			m.mu.Unlock()
			m.startAfterRestore(start)
			return PluginInfo{}, fmt.Errorf("не удалось заменить папку плагина: %w", err)
		}
	}
	if err := os.Rename(newDir, target); err != nil {
		if hadOld {
			if rerr := os.Rename(backup, target); rerr != nil {
				err = errors.Join(err, fmt.Errorf("откат: %w", rerr))
			} else if moved {
				if rerr := os.Rename(newData, oldData); rerr != nil {
					err = errors.Join(err, fmt.Errorf("откат данных: %w", rerr))
				}
			}
		}
		start := m.restoreLocked(id)
		m.mu.Unlock()
		m.startAfterRestore(start)
		return PluginInfo{}, fmt.Errorf("не удалось установить плагин: %w", err)
	}
	ne := m.loadEntryLocked(id) // заменяет запись-заглушку
	start := m.beginStartLocked(ne)
	m.mu.Unlock()

	if hadOld {
		_ = os.RemoveAll(backup)
	}
	if authorChanged {
		if err := m.purgeData(id, false); err != nil {
			m.logPlugin(id, "error", "не удалось очистить прежние данные плагина: "+err.Error())
		}
	}
	if start {
		_ = m.finishStart(ne) // ошибка запуска попадёт в PluginInfo.Error и в журнал
	}
	return m.infoOf(id), nil
}

// Delete останавливает плагин и удаляет его папку (с data/), флаг включения, настройки и KV-данные.
func (m *Manager) Delete(id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("недопустимый id плагина %q", id)
	}
	m.installMu.Lock()
	defer m.installMu.Unlock()

	target := filepath.Join(m.dir, id)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errClosed
	}
	if m.plugins[id] == nil {
		if _, err := os.Lstat(target); err != nil {
			m.mu.Unlock()
			return fmt.Errorf("плагин %q не найден", id)
		}
	}
	m.mu.Unlock()

	p, err := m.beginReplace(id)
	if err != nil {
		return err
	}
	if p != nil {
		p.stop()
	}

	stRoot := m.stagingRoot()
	m.mu.Lock()
	trash := ""
	var rerr error
	if _, err := os.Lstat(target); err == nil {
		// переименование (в т.ч. самой ссылки, если это симлинк) вместо удаления под локом
		if rerr = os.MkdirAll(stRoot, 0o700); rerr == nil {
			var tag string
			if tag, rerr = randHex(); rerr == nil {
				trash = filepath.Join(stRoot, "del-"+tag)
				rerr = os.Rename(target, trash)
			}
		}
	}
	if rerr != nil {
		start := m.restoreLocked(id)
		m.mu.Unlock()
		m.startAfterRestore(start)
		return fmt.Errorf("не удалось удалить плагин: %w", rerr)
	}
	delete(m.plugins, id)
	m.mu.Unlock()
	kerr := m.purgeData(id, true)

	if trash != "" {
		// RemoveAll не переходит по симлинкам: ссылка удаляется сама, а не её цель
		_ = os.RemoveAll(trash)
		_ = os.Remove(stRoot) // только если пусто
	}
	if kerr != nil {
		return kerr
	}
	return nil
}

// purgeData удаляет настройки и KV-данные плагина (и флаг включения, если withEnabled).
func (m *Manager) purgeData(id string, withEnabled bool) error {
	var errs []error
	keys, err := m.store.KVKeys(id)
	if err != nil {
		errs = append(errs, err)
	}
	for _, k := range keys {
		errs = append(errs, m.store.KVDelete(id, k))
	}
	errs = append(errs, m.store.KVDelete(kvSettings, id))
	if withEnabled {
		errs = append(errs, m.store.KVDelete(kvEnabled, id))
	}
	return errors.Join(errs...)
}

// beginReplace подменяет запись плагина заглушкой «обновляется» (её не запускают Scan и не обрабатывают Enable/Disable;
// Reload и ReloadAll ждут installMu) и возвращает работавший процесс для остановки вне m.mu. Вызывать под installMu.
func (m *Manager) beginReplace(id string) (*proc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errClosed
	}
	var p *proc
	if old := m.plugins[id]; old != nil {
		p = old.p
		old.p = nil // watch старого процесса увидит e.p != p и ничего не перезапустит
	}
	// starting=true защищает от запуска из Scan; прежняя запись (в т.ч. стартующая) становится stale
	m.plugins[id] = &entry{folder: id, starting: true, loadErr: installingText}
	return p, nil
}

// restoreLocked возвращает запись из файлов на диске после неудачной подмены. Под m.mu.
// true — запись надо запустить (finishStart после отпускания лока).
func (m *Manager) restoreLocked(id string) *entry {
	delete(m.plugins, id)
	if _, err := os.Lstat(filepath.Join(m.dir, id)); err != nil {
		return nil
	}
	e := m.loadEntryLocked(id)
	if m.beginStartLocked(e) {
		return e
	}
	return nil
}

func (m *Manager) startAfterRestore(e *entry) {
	if e != nil {
		_ = m.finishStart(e)
	}
}

func (m *Manager) infoOf(id string) PluginInfo {
	for _, pi := range m.List() {
		if pi.ID == id {
			return pi
		}
	}
	return PluginInfo{ID: id}
}
