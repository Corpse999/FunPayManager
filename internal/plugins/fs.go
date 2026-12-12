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
)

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
		if realBase, err := filepath.EvalSymlinks(base); err != nil || p == realBase {
			r.throw("fs.write: недопустимый путь")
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
