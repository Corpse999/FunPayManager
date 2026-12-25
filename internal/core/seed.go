package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"funpay-manager/internal/store"
)

const (
	seedKV     = "sys:core"
	seedMark   = "seeded:" // + id плагина: он уже копировался
	seedLegacy = "seeded"  // отметка версий, где встроенным был только автоответчик
)

// seedPlugins копирует встроенные плагины (папки в корне src) в каталог плагинов. Каждый копируется один раз, поэтому
// новый появляется и на уже работающей ноде, а удалённый пользователем не возвращается. Скопированный плагин выключен.
func seedPlugins(src fs.FS, dir, pluginsDir string, st *store.Store) error {
	entries, err := fs.ReadDir(src, ".")
	if err != nil {
		return err
	}
	_, legacy, err := st.KVGet(seedKV, seedLegacy)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue // README и прочее в корне
		}
		id := e.Name()
		_, done, err := st.KVGet(seedKV, seedMark+id)
		if err == nil && !done {
			if !legacy || id != "autoresponder" {
				err = seedPlugin(src, id, dir, pluginsDir, st)
			}
			if err == nil {
				err = st.KVSet(seedKV, seedMark+id, "1")
			}
		}
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return st.KVSet(seedKV, seedLegacy, "1") // её поймёт и прежняя версия, если к ней вернутся
}

// seedPlugin копирует один плагин. Уже существующая папка с таким id принадлежит пользователю и не меняется.
func seedPlugin(src fs.FS, id, dir, pluginsDir string, st *store.Store) error {
	target := filepath.Join(pluginsDir, id)
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Папки нет, а настройки и данные могли остаться от другого плагина с этим id: новому коду они не достаются.
	if err := st.KVPurge(id, [2]string{"sys:settings", id}, [2]string{"sys:enabled", id}); err != nil {
		return err
	}
	sub, err := fs.Sub(src, id)
	if err != nil {
		return err
	}
	// Папка появляется целиком: прерванное копирование не оставит плагин без части файлов.
	tmp, err := os.MkdirTemp(dir, ".plugin-seed-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, id)
	if err := fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		to := filepath.Join(stage, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o600)
	}); err != nil {
		return err
	}
	return os.Rename(stage, target)
}
