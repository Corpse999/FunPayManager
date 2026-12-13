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
	"time"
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
	keepStage := false // откат не удался: прежняя версия может лежать в каталоге подготовки
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stRoot)
		}
	}()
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

	// автор сменился — данные прежнего плагина с этим id новому не достаются. Если прежний автор
	// неизвестен (папки нет или manifest не читается), считаем, что сменился: оставшиеся от удалённой
	// вручную или повреждённой установки настройки, KV и флаг включения новому коду не отдаём.
	authorChanged, authorUnknown := false, false
	if old, err := loadManifest(m.dir, id); err != nil {
		authorChanged, authorUnknown = true, true
	} else if old.Author != man.Author {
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

	// 1а. автор сменился: прежний код должен полностью затихнуть ДО подмены, иначе его запоздалый
	// kv.set или fs.write переживёт очистку данных (шаг 2а) и достанется новой версии. Ждём все процессы
	// прежнего кода: и подключённый, и ещё запускающиеся или устаревшие (Enable/Scan/автоперезапуск/Reload).
	// Сами данные здесь не трогаются: если установка сорвётся, прежняя версия вернётся вместе с ними.
	if authorChanged {
		if qerr := m.quiesce(id, m.timeout+30*time.Second); qerr != nil {
			m.mu.Lock()
			start := m.restoreLocked(id)
			m.mu.Unlock()
			m.startAfterRestore(start)
			return PluginInfo{}, fmt.Errorf("не удалось остановить прежнюю версию плагина: %w", qerr)
		}
	}

	// 1б. Обновление не наследует утверждение запуска: совпадение автора и прав в manifest не доказывает,
	// что пакет выпустил прежний автор (подписи нет). Пользователь включает новую версию сам. Метка
	// пишется ДО подмены папки: если запись в базу не удалась, установка отменяется, иначе после
	// перезапуска ноды новый код стартовал бы по прежнему отпечатку.
	// Если прежний автор неизвестен, флаг включения удаляется вместе с остальными данными (шаг 2а),
	// поэтому прежнее утверждение не учитывается.
	var (
		prevApproval string
		wasApproved  bool
		aerr         error
	)
	if !authorUnknown {
		prevApproval, wasApproved, aerr = m.store.KVGet(kvEnabled, id)
	}
	if aerr == nil && wasApproved {
		aerr = m.store.KVSet(kvEnabled, id, pendingUpdate)
	}
	if aerr != nil {
		m.mu.Lock()
		start := m.restoreLocked(id)
		m.mu.Unlock()
		m.startAfterRestore(start)
		return PluginInfo{}, fmt.Errorf("не удалось сохранить состояние плагина: %w", aerr)
	}
	// undoApproval возвращает прежнее утверждение, если новая версия так и не установилась.
	undoApproval := func() {
		if wasApproved {
			_ = m.store.KVSet(kvEnabled, id, prevApproval)
		}
	}

	// 2. подмена папки под m.mu: Scan/Reload не увидят промежуточное состояние
	target := filepath.Join(m.dir, id)
	backup := filepath.Join(stage, "old")
	m.mu.Lock()
	if m.closed {
		undoApproval()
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
				undoApproval()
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
			undoApproval()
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
		undoApproval()
		start := m.restoreLocked(id)
		m.mu.Unlock()
		m.startAfterRestore(start)
		return PluginInfo{}, fmt.Errorf("не удалось установить плагин: %w", err)
	}

	// 2а. автор сменился: настройки, KV и (если прежний автор неизвестен) флаг включения прежнего плагина
	// удаляются одной транзакцией. Запись всё ещё заглушка «обновляется», поэтому новый код до очистки
	// запуститься не может. Очистка не удалась — подмена откатывается, данные остаются у прежней версии.
	// data/ при смене автора не переносится (moved == false): прежняя папка данных лежит в backup.
	if authorChanged {
		if perr := m.purgeData(id, authorUnknown); perr != nil {
			err := fmt.Errorf("не удалось очистить данные прежнего автора плагина: %w", perr)
			if rerr := unswap(target, newDir, backup, hadOld); rerr != nil {
				// новая версия могла остаться на диске рядом с данными прежнего автора. Убираем её:
				// сначала manifest (без него код не загрузится, а следующая установка сочтёт автора
				// неизвестным и очистит данные), затем папку целиком. Прежняя версия остаётся в каталоге
				// подготовки до следующей установки — её можно вернуть вручную.
				_ = m.store.KVDelete(kvEnabled, id)
				keepStage = true
				if _, serr := os.Stat(filepath.Join(target, "manifest.json")); serr == nil {
					if derr := os.Remove(filepath.Join(target, "manifest.json")); derr != nil {
						rerr = errors.Join(rerr, fmt.Errorf("удаление manifest новой версии: %w", derr))
					}
					_ = os.RemoveAll(target)
				}
				err = errors.Join(err, fmt.Errorf("откат: %w; прежняя версия: %s", rerr, backup))
			} else {
				undoApproval()
			}
			start := m.restoreLocked(id)
			m.mu.Unlock()
			m.startAfterRestore(start)
			return PluginInfo{}, err
		}
	}
	ne := m.loadEntryLocked(id) // заменяет запись-заглушку
	if wasApproved {
		// метка уже в базе; дублируем в памяти на случай, если loadEntryLocked не смог её прочитать
		ne.enabled = false
		if ne.man.ID != "" {
			ne.reapprove, ne.loadErr = true, updateText
		}
	}
	r := m.beginStartLocked(ne)
	m.mu.Unlock()
	if authorChanged {
		m.forgetSecrets(id) // значения secret прежнего автора больше не нужны для маскирования
	}

	if hadOld {
		_ = os.RemoveAll(backup)
	}
	if r != nil {
		_ = m.finishStart(r) // ошибка запуска попадёт в PluginInfo.Error и в журнал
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
	// ждём все процессы плагина, в том числе ещё запускающиеся: иначе их запоздалый kv.set или
	// fs.write переживёт очистку и достанется следующей установке с этим id
	if qerr := m.quiesce(id, m.timeout+30*time.Second); qerr != nil {
		m.mu.Lock()
		start := m.restoreLocked(id)
		m.mu.Unlock()
		m.startAfterRestore(start)
		return fmt.Errorf("не удалось остановить плагин: %w", qerr)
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
	m.forgetSecrets(id)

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
// Удаление идёт одной транзакцией: при ошибке не удаляется ничего.
func (m *Manager) purgeData(id string, withEnabled bool) error {
	if m.testPurgeErr != nil {
		return m.testPurgeErr
	}
	pairs := [][2]string{{kvSettings, id}}
	if withEnabled {
		pairs = append(pairs, [2]string{kvEnabled, id})
	}
	return m.store.KVPurge(id, pairs...)
}

// unswap отменяет подмену папки: новая версия уходит обратно в newDir, прежняя возвращается из backup.
func unswap(target, newDir, backup string, hadOld bool) error {
	if err := os.Rename(target, newDir); err != nil {
		return err
	}
	if hadOld {
		return os.Rename(backup, target)
	}
	return nil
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
// Не nil — запись надо запустить (finishStart после отпускания лока).
func (m *Manager) restoreLocked(id string) *startReq {
	delete(m.plugins, id)
	if _, err := os.Lstat(filepath.Join(m.dir, id)); err != nil {
		return nil
	}
	return m.beginStartLocked(m.loadEntryLocked(id))
}

func (m *Manager) startAfterRestore(r *startReq) {
	if r != nil {
		_ = m.finishStart(r)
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
