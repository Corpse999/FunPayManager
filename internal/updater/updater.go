// Package updater проверяет новые релизы панели на GitHub и обновляет exe панели на месте.
//
// Источник обновлений зашит в код (Repo), адреса загрузки строятся из него же, а не берутся из ответа API.
// Целостность exe проверяется по SHA256SUMS из того же релиза. Доверие к самому релизу опирается на TLS GitHub
// и на доступ к репозиторию: подписи кода у релизов нет.
package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Repo — репозиторий GitHub, из релизов которого берутся обновления.
const Repo = "Corpse999/FunPayManager"

// Version — версия панели. Задаётся при сборке релиза:
// -ldflags "-X funpay-manager/internal/updater.Version=0.2.1". "dev" — сборка из исходников.
var Version = "dev"

const (
	maxAPIBody   = 2 << 20   // ответ API о релизе
	maxSumsBody  = 64 << 10  // SHA256SUMS
	maxExeSize   = 256 << 20 // exe панели
	checkTimeout = 20 * time.Second
	installLimit = 15 * time.Minute
	oldSuffix    = ".old"
	tmpPattern   = ".FunpayManager-update-*.exe"
)

// Хосты, на которые разрешены запросы и редиректы (файлы релиза отдаются через CDN GitHub).
var defaultHosts = map[string]bool{
	"api.github.com":                       true,
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
}

// ErrBusy — обновление уже выполняется.
var ErrBusy = errors.New("Обновление уже выполняется")

// Info — результат проверки обновлений для интерфейса.
type Info struct {
	Current     string `json:"current"`     // текущая версия ("dev" для сборки из исходников)
	Latest      string `json:"latest"`      // последняя опубликованная версия без "v"
	HasUpdate   bool   `json:"hasUpdate"`   // последняя версия новее текущей
	CanInstall  bool   `json:"canInstall"`  // обновление можно установить из приложения
	Reason      string `json:"reason"`      // почему нельзя установить из приложения (если HasUpdate && !CanInstall)
	PublishedAt string `json:"publishedAt"` // дата публикации релиза (RFC 3339)
	Installed   bool   `json:"installed"`   // обновление уже установлено, ждёт перезапуска программы
}

// Progress — ход загрузки. Total = 0, если размер неизвестен.
type Progress struct {
	Done  int64 `json:"done"`
	Total int64 `json:"total"`
}

// Updater проверяет и устанавливает обновления. Нулевое значение не готово к работе: используйте New.
type Updater struct {
	Current string // текущая версия
	ExePath string // путь к exe, который заменяется; пустой — os.Executable()
	// Supported — платформа, для которой публикуется exe (windows/amd64).
	Supported bool

	apiBase string
	dlBase  string
	hosts   map[string]bool
	client  *http.Client
	busy    sync.Mutex
	mu      sync.Mutex
	lastTag string // тег последнего успешно проверенного релиза
	// installed — версия, установленная в этом процессе (exe уже заменён, нужен перезапуск).
	installed string

	nodeRels   []nodeRelease // последний полученный список версий ноды
	nodeRelsAt time.Time
}

// rename — os.Rename; подменяется в тестах, чтобы проверить откат.
var rename = os.Rename

// New создаёт Updater для текущей сборки.
func New() *Updater {
	return newUpdater(Version, "https://api.github.com", "https://github.com", defaultHosts, http.DefaultTransport)
}

func newUpdater(current, apiBase, dlBase string, hosts map[string]bool, rt http.RoundTripper) *Updater {
	u := &Updater{
		Current:   current,
		Supported: runtime.GOOS == "windows" && runtime.GOARCH == "amd64",
		apiBase:   apiBase,
		dlBase:    dlBase,
		hosts:     hosts,
	}
	u.client = &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("слишком много перенаправлений")
			}
			return u.checkURL(req)
		},
	}
	return u
}

func (u *Updater) checkURL(req *http.Request) error {
	if req.URL.Scheme != "https" || !u.hosts[strings.ToLower(req.URL.Hostname())] {
		return fmt.Errorf("недопустимый адрес загрузки: %s", req.URL.Host)
	}
	return nil
}

// ---- версии ----

var semverRe = regexp.MustCompile(`^v?(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

type semver struct {
	core [3]int
	pre  []string
}

func parseVersion(s string) (semver, bool) {
	m := semverRe.FindStringSubmatch(s)
	if m == nil || len(s) > 64 {
		return semver{}, false
	}
	var v semver
	for i := 0; i < 3; i++ {
		v.core[i], _ = strconv.Atoi(m[i+1])
	}
	if m[4] != "" {
		v.pre = strings.Split(m[4], ".")
	}
	return v, true
}

// compareVersions сравнивает версии по правилам SemVer 2.0 (без метаданных сборки).
func compareVersions(a, b semver) int {
	for i := 0; i < 3; i++ {
		if a.core[i] != b.core[i] {
			return cmpInt(a.core[i], b.core[i])
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0
	case len(a.pre) == 0:
		return 1
	case len(b.pre) == 0:
		return -1
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		xn, xerr := strconv.Atoi(x)
		yn, yerr := strconv.Atoi(y)
		switch {
		case xerr == nil && yerr == nil:
			if xn != yn {
				return cmpInt(xn, yn)
			}
		case xerr == nil:
			return -1
		case yerr == nil:
			return 1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(a.pre), len(b.pre))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ---- проверка ----

type ghRelease struct {
	TagName     string `json:"tag_name"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	Assets      []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// latest — разобранный последний релиз.
type latest struct {
	tag     string // как в репозитории, "v1.2.3"
	version string // "1.2.3"
	sv      semver
	asset   string // имя exe панели в релизе
	size    int64  // размер exe по данным API (0 — нет exe)
	hasSums bool
	pub     string
}

func assetName(version string) string { return "FunpayManager-" + version + "-windows-amd64.exe" }

// get выполняет GET; api — запрос к API GitHub (у него свои лимиты и свой смысл 403/404).
func (u *Updater) get(ctx context.Context, url string, accept string, api bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if err := u.checkURL(req); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "FunpayManager-updater/"+u.Current)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := u.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("GitHub не ответил вовремя. Попробуйте позже")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Не удалось связаться с GitHub. Проверьте подключение к интернету")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if !api {
			return nil, fmt.Errorf("Не удалось скачать файл обновления (HTTP %d). Попробуйте позже или скачайте вручную", resp.StatusCode)
		}
		switch resp.StatusCode {
		case http.StatusForbidden, http.StatusTooManyRequests:
			return nil, errors.New("GitHub временно ограничил число запросов. Попробуйте позже")
		case http.StatusNotFound:
			return nil, errors.New("Опубликованных версий пока нет")
		}
		return nil, fmt.Errorf("GitHub ответил с ошибкой (HTTP %d)", resp.StatusCode)
	}
	return resp, nil
}

func (u *Updater) fetchLatest(ctx context.Context) (*latest, error) {
	resp, err := u.get(ctx, u.apiBase+"/repos/"+Repo+"/releases/latest", "application/vnd.github+json", true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(&rel); err != nil {
		return nil, errors.New("Не удалось разобрать ответ GitHub")
	}
	sv, ok := parseVersion(rel.TagName)
	if !ok || rel.Draft || !strings.HasPrefix(rel.TagName, "v") {
		return nil, errors.New("Последний релиз имеет неожиданный формат версии")
	}
	l := &latest{tag: rel.TagName, version: strings.TrimPrefix(rel.TagName, "v"), sv: sv, pub: rel.PublishedAt}
	l.asset = assetName(l.version)
	for _, a := range rel.Assets {
		switch a.Name {
		case l.asset:
			l.size = a.Size
		case "SHA256SUMS":
			l.hasSums = true
		}
	}
	u.mu.Lock()
	u.lastTag = l.tag
	u.mu.Unlock()
	return l, nil
}

// info собирает Info по релизу; error — причина, по которой установить нельзя.
func (u *Updater) info(l *latest) (Info, error) {
	in := Info{Current: u.Current, Latest: l.version, PublishedAt: l.pub}
	u.mu.Lock()
	inst := u.installed
	u.mu.Unlock()
	if inst != "" {
		in.Installed = true
		in.Reason = "Версия " + inst + " установлена. Перезапустите программу, чтобы она заработала"
		return in, errors.New(in.Reason)
	}
	cur, ok := parseVersion(u.Current)
	if !ok {
		// сборка из исходников: сравнивать не с чем, обновление — вручную
		in.Reason = "Сборка из исходников обновляется вручную"
		return in, errors.New(in.Reason)
	}
	in.HasUpdate = compareVersions(l.sv, cur) > 0
	var why string
	switch {
	case !in.HasUpdate:
		why = "Установлена последняя версия"
	case !u.Supported:
		why = "Автообновление доступно только в Windows (x64)"
	case l.size <= 0 || !l.hasSums:
		why = "В релизе нет файла панели или контрольных сумм. Скачайте обновление вручную"
	case l.size > maxExeSize:
		why = "Файл обновления слишком большой"
	}
	if why != "" {
		in.Reason = why
		return in, errors.New(why)
	}
	in.CanInstall = true
	return in, nil
}

// Check запрашивает последний релиз и сравнивает его с текущей версией.
func (u *Updater) Check(ctx context.Context) (Info, error) {
	u.mu.Lock()
	inst := u.installed
	u.mu.Unlock()
	if inst != "" { // exe уже заменён: сеть не нужна, ответ не зависит от GitHub
		return Info{Current: u.Current, Latest: inst, Installed: true,
			Reason: "Версия " + inst + " установлена. Перезапустите программу, чтобы она заработала"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	l, err := u.fetchLatest(ctx)
	if err != nil {
		return Info{Current: u.Current}, err
	}
	in, _ := u.info(l)
	return in, nil
}

// ReleasePage — страница последнего проверенного релиза (или списка релизов).
func (u *Updater) ReleasePage() string {
	u.mu.Lock()
	tag := u.lastTag
	u.mu.Unlock()
	if tag == "" {
		return "https://github.com/" + Repo + "/releases/latest"
	}
	return "https://github.com/" + Repo + "/releases/tag/" + tag
}

// ---- установка ----

// Install скачивает последнюю версию, проверяет контрольную сумму и подменяет exe.
// Текущий exe переименовывается в <exe>.old (Windows не даёт удалить запущенный файл), его удаляет Cleanup
// при следующем запуске. После успешного Install приложение нужно перезапустить.
func (u *Updater) Install(ctx context.Context, progress func(Progress)) (Info, error) {
	if !u.busy.TryLock() {
		return Info{Current: u.Current}, ErrBusy
	}
	defer u.busy.Unlock()

	ctx, cancel := context.WithTimeout(ctx, installLimit)
	defer cancel()

	// Релиз запрашивается заново: адрес и версия не берутся из интерфейса.
	l, err := u.fetchLatest(ctx)
	if err != nil {
		return Info{Current: u.Current}, err
	}
	in, err := u.info(l)
	if err != nil {
		return in, err
	}

	exe, err := u.exePath()
	if err != nil {
		return in, err
	}
	want, err := u.fetchSum(ctx, l)
	if err != nil {
		return in, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(exe), tmpPattern)
	if err != nil {
		return in, writeErr(filepath.Dir(exe), err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	got, err := u.download(ctx, l, tmp, progress)
	if err != nil {
		return in, err
	}
	if err := tmp.Sync(); err != nil {
		return in, writeErr(filepath.Dir(exe), err)
	}
	if err := tmp.Close(); err != nil {
		return in, writeErr(filepath.Dir(exe), err)
	}
	if got != want {
		return in, errors.New("Контрольная сумма скачанного файла не совпала. Обновление отменено")
	}
	if err := replaceExe(exe, tmpName); err != nil {
		return in, err
	}
	ok = true
	u.mu.Lock()
	u.installed = l.version
	u.mu.Unlock()
	in.Installed, in.CanInstall = true, false
	return in, nil
}

// Executable — путь к exe, который заменяет Install (с раскрытыми символическими ссылками).
func (u *Updater) Executable() (string, error) { return u.exePath() }

func (u *Updater) exePath() (string, error) {
	p := u.ExePath
	if p == "" {
		var err error
		if p, err = os.Executable(); err != nil {
			return "", errors.New("Не удалось определить путь к программе")
		}
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p, nil
}

func writeErr(dir string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("Нет прав на запись в папку программы (%s). Скачайте новую версию вручную или запустите программу из папки, доступной для записи", dir)
	}
	return fmt.Errorf("Не удалось сохранить обновление: %v", err)
}

var sumLineRe = regexp.MustCompile(`^([0-9a-fA-F]{64}) [ *]?(.+)$`)

func (u *Updater) fetchSum(ctx context.Context, l *latest) (string, error) {
	resp, err := u.get(ctx, u.dlBase+"/"+Repo+"/releases/download/"+l.tag+"/SHA256SUMS", "", false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSumsBody+1))
	if err != nil {
		return "", errors.New("Не удалось скачать контрольные суммы")
	}
	if len(body) > maxSumsBody {
		return "", errors.New("Файл контрольных сумм слишком большой")
	}
	sum := ""
	for _, line := range strings.Split(string(body), "\n") {
		m := sumLineRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil || m[2] != l.asset {
			continue
		}
		h := strings.ToLower(m[1])
		if sum != "" && sum != h {
			return "", errors.New("В контрольных суммах противоречивые записи. Обновление отменено")
		}
		sum = h
	}
	if sum == "" {
		return "", errors.New("В контрольных суммах нет файла панели. Скачайте обновление вручную")
	}
	return sum, nil
}

// download пишет exe в w и возвращает его SHA-256 (hex).
func (u *Updater) download(ctx context.Context, l *latest, w io.Writer, progress func(Progress)) (string, error) {
	resp, err := u.get(ctx, u.dlBase+"/"+Repo+"/releases/download/"+l.tag+"/"+l.asset, "application/octet-stream", false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	total := l.size
	if resp.ContentLength > maxExeSize {
		return "", errors.New("Файл обновления слишком большой")
	}
	h := sha256.New()
	pw := &progressWriter{total: total, fn: progress}
	n, err := io.Copy(io.MultiWriter(w, h, pw), io.LimitReader(resp.Body, maxExeSize+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("Загрузка обновления прервана")
		}
		var pe *fs.PathError
		if errors.As(err, &pe) {
			return "", writeErr(filepath.Dir(pe.Path), err)
		}
		return "", errors.New("Загрузка обновления прервалась. Попробуйте ещё раз")
	}
	if n > maxExeSize {
		return "", errors.New("Файл обновления слишком большой")
	}
	if total > 0 && n != total {
		return "", errors.New("Файл обновления скачался не полностью. Попробуйте ещё раз")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type progressWriter struct {
	done, total int64
	last        time.Time
	fn          func(Progress)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.fn != nil && (time.Since(p.last) >= 150*time.Millisecond || p.done == p.total) {
		p.last = time.Now()
		p.fn(Progress{Done: p.done, Total: p.total})
	}
	return len(b), nil
}

// replaceExe ставит newPath на место exe; старый exe остаётся как exe+".old".
func replaceExe(exe, newPath string) error {
	if !looksLikePE(newPath) {
		return errors.New("Скачанный файл не похож на программу Windows. Обновление отменено")
	}
	old := exe + oldSuffix
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return writeErr(filepath.Dir(exe), err)
	}
	if err := rename(exe, old); err != nil {
		return writeErr(filepath.Dir(exe), err)
	}
	if err := rename(newPath, exe); err != nil {
		if rerr := rename(old, exe); rerr != nil {
			return fmt.Errorf("Не удалось установить обновление, и прежняя версия осталась в %s: переименуйте её обратно в %s", old, filepath.Base(exe))
		}
		return writeErr(filepath.Dir(exe), err)
	}
	return nil
}

func looksLikePE(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [2]byte
	_, err = io.ReadFull(f, b[:])
	return err == nil && b[0] == 'M' && b[1] == 'Z'
}

// Cleanup удаляет остатки прошлого обновления рядом с exe (<exe>.old и недокачанные файлы).
func (u *Updater) Cleanup() {
	exe, err := u.exePath()
	if err != nil {
		return
	}
	os.Remove(exe + oldSuffix)
	if m, err := filepath.Glob(filepath.Join(filepath.Dir(exe), tmpPattern)); err == nil {
		for _, p := range m {
			if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > time.Hour {
				os.Remove(p)
			}
		}
	}
}
