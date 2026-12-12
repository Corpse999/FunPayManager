package core

import (
	"io/fs"
	"os"
	"path/filepath"
)

// seedPlugins копирует примеры плагинов из src в dst, только если в dst нет ни одной папки.
// Плагины по умолчанию выключены (включение хранится в БД).
func seedPlugins(src fs.FS, dst string) ([]string, error) {
	entries, err := os.ReadDir(dst)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			return nil, nil
		}
	}
	var names []string
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		// только каталоги плагинов (manifest.json внутри); README и прочее в корне не копируем
		target := filepath.Join(dst, filepath.FromSlash(p))
		if d.IsDir() {
			if filepath.Dir(filepath.FromSlash(p)) == "." {
				names = append(names, p)
			}
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() || filepath.Dir(filepath.FromSlash(p)) == "." {
			return nil
		}
		b, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})

	return names, err
}
