package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"
)

const (
	maxFileSize  = 5 * 1024 * 1024
	maxListItems = 1000
	// maxDataBytes и maxDataEntries — квота папки data/ одного плагина: суммарный размер файлов
	// и число файлов и папок. Без неё плагин с правом fs мог бы заполнить диск сервера.
	maxDataBytes   = 50 * 1024 * 1024
	maxDataEntries = 2000
)

var errQuota = errors.New("превышена квота папки data")

// dataUsage считает размер обычных файлов и число элементов (файлов и папок) внутри root.
// Симлинки не разыменовываются (плагин создать их не может, но учитываются как элементы).
func dataUsage(root string) (size int64, entries int, err error) {
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if path == root {
			return nil
		}
		entries++
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			size += info.Size()
		}
		return nil
	})
	return size, entries, err
}

// checkQuota проверяет, что запись size байт в файл p (внутри realBase) не выведет data/ за квоту.
// Запись, которая не увеличивает объём и не создаёт элементов, разрешена всегда: так плагин может
// уменьшить данные, уже превышающие квоту (например, после её введения).
func checkQuota(realBase, p string, size int64) error {
	used, entries, err := dataUsage(realBase)
	if err != nil {
		return err
	}
	var oldSize int64
	newEntries := 0
	if fi, err := os.Lstat(p); err == nil {
		if fi.Mode().IsRegular() {
			oldSize = fi.Size()
		}
	} else {
		// недостающие элементы пути: сам файл и папки, которые создаст MkdirAll
		for cur := p; cur != realBase && within(realBase, cur); cur = filepath.Dir(cur) {
			if _, err := os.Lstat(cur); err == nil {
				break
			}
			newEntries++
		}
	}
	if size > oldSize && used-oldSize+size > maxDataBytes {
		return errQuota
	}
	if newEntries > 0 && entries+newEntries > maxDataEntries {
		return errQuota
	}
	return nil
}

// dataDir — единственная папка, доступная плагину: <dir>/<id>/data.
// Сама data не должна быть симлинком/junction: иначе её цель стала бы «корнем».
func (r *runtime) dataDir() (string, error) {
	realRoot, err := filepath.EvalSymlinks(r.root)
	if err != nil {
		return "", err
	}
	d := filepath.Join(r.root, "data")
	fi, err := os.Lstat(d)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", err
		}
		fi, err = os.Lstat(d)
	}
	if err != nil {
		return "", err
	}
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.IsDir() {
		return "", errors.New("data не является обычной папкой")
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(realRoot, real); err != nil || rel != "data" {
		return "", errors.New("data указывает за пределы папки плагина")
	}
	return d, nil
}

func (r *runtime) fsPath(call goja.FunctionCall, i int) string {
	rel := r.argString(call, i, "path", 1024)
	base, err := r.dataDir()
	if err != nil {
		r.throw("fs: хранилище недоступно")
	}
	p, err := safeJoin(base, rel)
	if err != nil {
		r.throw("fs: недопустимый путь")
	}
	return p
}

func (r *runtime) installFS(fpm *goja.Object) *goja.Object {
	fo := r.newObj(fpm, "fs")
	_ = fo.Set("read", r.fn(func(call goja.FunctionCall) goja.Value {
		p := r.fsPath(call, 0)
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			r.throw("fs.read: файл не найден")
		}
		if st.Size() > maxFileSize {
			r.throw("fs.read: файл больше %d байт", maxFileSize)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			r.throw("fs.read: ошибка чтения")
		}
		return r.vm.ToValue(strings.ToValidUTF8(string(b), "\uFFFD"))
	}))
	_ = fo.Set("write", r.fn(func(call goja.FunctionCall) goja.Value {
		p := r.fsPath(call, 0)
		data := r.argString(call, 1, "data", maxFileSize)
		if !utf8.ValidString(data) {
			r.throw("fs.write: данные должны быть корректной строкой")
		}
		base, _ := r.dataDir()
		realBase, err := filepath.EvalSymlinks(base)
		if err != nil || p == realBase {
			r.throw("fs.write: недопустимый путь")
		}
		if err := checkQuota(realBase, p, int64(len(data))); err != nil {
			if errors.Is(err, errQuota) {
				r.throw("fs.write: превышена квота папки data (%d МБ, %d файлов и папок)", maxDataBytes>>20, maxDataEntries)
			}
			r.throw("fs.write: ошибка записи")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			r.throw("fs.write: ошибка записи")
		}
		// MkdirAll мог создать каталоги: перепроверяем итоговый путь.
		if _, err := safeJoin(base, relTo(base, p)); err != nil {
			r.throw("fs.write: недопустимый путь")
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			r.throw("fs.write: ошибка записи")
		}
		return goja.Undefined()
	}))
	_ = fo.Set("exists", r.fn(func(call goja.FunctionCall) goja.Value {
		p := r.fsPath(call, 0)
		_, err := os.Stat(p)
		return r.vm.ToValue(err == nil)
	}))
	_ = fo.Set("remove", r.fn(func(call goja.FunctionCall) goja.Value {
		p := r.fsPath(call, 0)
		base, _ := r.dataDir()
		if realBase, err := filepath.EvalSymlinks(base); err != nil || p == realBase {
			r.throw("fs.remove: недопустимый путь")
		}
		if err := os.Remove(p); err != nil {
			r.throw("fs.remove: не удалось удалить (файл не найден или папка не пуста)")
		}
		return goja.Undefined()
	}))
	_ = fo.Set("list", r.fn(func(call goja.FunctionCall) goja.Value {
		rel := ""
		if v := call.Argument(0); !goja.IsUndefined(v) && !goja.IsNull(v) {
			rel = r.argString(call, 0, "path", 1024)
		}
		base, err := r.dataDir()
		if err != nil {
			r.throw("fs: хранилище недоступно")
		}
		p, err := safeJoin(base, rel)
		if err != nil {
			r.throw("fs: недопустимый путь")
		}
		ents, err := os.ReadDir(p)
		if err != nil {
			r.throw("fs.list: папка не найдена")
		}
		sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
		type item struct {
			Name string `json:"name"`
			Dir  bool   `json:"dir"`
			Size int64  `json:"size"`
		}
		out := []item{}
		for _, e := range ents {
			if len(out) >= maxListItems {
				break
			}
			it := item{Name: e.Name(), Dir: e.IsDir()}
			if e.Type()&os.ModeSymlink != 0 {
				continue // симлинки плагину не показываем
			}
			if info, err := e.Info(); err == nil && !it.Dir {
				it.Size = info.Size()
			}
			out = append(out, it)
		}
		v, err := r.toJS(out)
		if err != nil {
			r.throw("fs.list: ошибка")
		}
		return v
	}))
	return fo
}

func relTo(base, p string) string {
	rb, err := filepath.EvalSymlinks(base)
	if err != nil {
		return ".."
	}
	rel, err := filepath.Rel(rb, p)
	if err != nil {
		return ".."
	}
	return filepath.ToSlash(rel)
}
