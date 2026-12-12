package plugins

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var winReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}

func isReservedName(p string) bool {
	base := strings.ToLower(p)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if winReserved[base] || base == "conin$" || base == "conout$" {
		return true
	}
	r := []rune(base)
	if len(r) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) {
		switch c := r[3]; {
		case c >= '0' && c <= '9', c == '¹', c == '²', c == '³':
			return true
		}
	}
	return false
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

var errPathEscape = errors.New("путь вне разрешённой папки")

// safeJoin превращает относительный путь rel в абсолютный внутри root. root должен существовать.
// Запрещены абсолютные пути, "..", диски/потоки (":"), зарезервированные имена Windows,
// а также любые пути, которые после EvalSymlinks (симлинки, junction) выходят за root.
// Возвращается путь, построенный от реального пути root.
func safeJoin(root, rel string) (string, error) {
	if strings.ContainsRune(rel, 0) || strings.Contains(rel, ":") {
		return "", errPathEscape
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(rel, "/") {
		return "", errPathEscape
	}
	var parts []string
	for _, p := range strings.Split(rel, "/") {
		switch {
		case p == "" || p == ".":
			continue
		case p == "..":
			return "", errPathEscape
		case strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") || isReservedName(p):
			return "", errPathEscape
		}
		parts = append(parts, p)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(realRoot, filepath.FromSlash(path.Join(parts...)))
	cur := full
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", errPathEscape
		}
		cur = parent
	}
	realCur, err := filepath.EvalSymlinks(cur)
	if err != nil || !within(realRoot, realCur) {
		return "", errPathEscape
	}
	rest, err := filepath.Rel(cur, full)
	if err != nil {
		return "", errPathEscape
	}
	res := filepath.Join(realCur, rest)
	if !within(realRoot, res) {
		return "", errPathEscape
	}
	return res, nil
}
