//go:build linux

package panel

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	updRepo = "ghcr.io/corpse999/funpay-manager-node"
	updOld  = "0.3.0"
	updNew  = "0.3.1-beta"
)

// fakeDocker — подставной docker: том — каталог data, «запущенная нода» — файл running с версией. Запуск версии
// оставляет в данных файл ran-<версия>. fail — операции, которые падают; kill — операция, после которой помощника
// убивают (как при отключении питания); once — операции, которые падают один раз; outage «<операция> <n>» — на этой
// операции Docker пропадает на n вызовов; inject-<операция> — запрос, который нода кладёт во время операции; broken/<версия> — нода этой версии не становится здоровой.
const fakeDocker = `#!/usr/bin/env bash
set -uo pipefail
F=$FAKE
op() {
	echo "$1" >>"$F/log"
	if [ -e "$F/inject-$1" ]; then mv "$F/inject-$1" "${JOURNAL_FILE%/state/journal}/in/request"; fi
	if [ -e "$F/kill" ] && [ "$(cat "$F/kill")" = "$1" ]; then rm -f "$F/kill"; kill -9 "$(cat "$F/pid")"; exit 1; fi
	if grep -qx -- "$1" "$F/fail" 2>/dev/null; then exit 1; fi
	if [ "$(cat "$F/once" 2>/dev/null)" = "$1" ]; then rm "$F/once"; exit 1; fi
	if [ -e "$F/outage" ]; then
		read -r o n <"$F/outage"
		if [ "$o" = "$1" ]; then rm "$F/outage"; echo "$n" >"$F/down"; exit 1; fi
	fi
}
if [ -e "$F/down" ]; then
	n=$(($(cat "$F/down") - 1))
	if [ "$n" -gt 0 ]; then echo "$n" >"$F/down"; else rm "$F/down"; fi
	exit 1
fi
case "$1" in
	info) ;;
	pull) v=${3##*:}; [ -e "$F/images/$v" ] || exit 1; op pull ;;
	image) cat "$F/images/${5##*:}" ;;
	volume) if [ "$2" = ls ]; then cat "$F/volumes" 2>/dev/null; else [ "$3" = funpay-node_fpm-data ]; fi ;;
	container) exit 1 ;;
	rm) ;;
	inspect) v=$(cat "$F/running" 2>/dev/null) || { echo "exited//0/id"; exit 0; }
		if [ -e "$F/broken/$v" ]; then echo "restarting//4/id-$v"; else echo "running/healthy/0/id-$v"; fi ;;
	compose)
		file=$5; shift 5
		case "$1" in
			ps) if [ -e "$F/none" ]; then :; elif [ "$2" = -q ] && [ ! -e "$F/running" ]; then :; else echo id; fi ;;
			stop) [ ! -e "$F/none" ] || exit 1; rm -f "$F/running"; op stop ;;
			up) v=$(sed -n 's/^    image: .*://p' "$file"); [ -e "$F/images/$v" ] || exit 1
				echo "$v" >"$F/running"; touch "$F/data/ran-$v"; op "up-$v" ;;
			*) echo "неизвестно: compose $*" >&2; exit 64 ;;
		esac ;;
	run)
		while [ "$1" != --entrypoint ]; do shift; done
		prog=${2##*/}; shift 3
		[ ! -e "$F/running" ] || { echo "нода работает" >&2; exit 65; }
		uid=$(cat "$F/uid" 2>/dev/null || id -u)
		args=(); for a in "$@"; do a=${a//10001/$uid}; args+=("${a//\/data/$F/data}"); done
		case "$prog $1" in
			"chmod -R") chmod "${args[@]}" ;;
			"tar -C") op backup; tar "${args[@]}" ;;
			"tar -tf") tar "${args[@]}" ;;
			"sh -c") if [[ "$2" == *"tar -xf"* ]]; then
					if [ "$(cat "$F/kill" 2>/dev/null)" = restore ]; then rm -f "$F/data/vault.dat"; fi
					op restore
				fi
				sh "${args[@]}" ;;
			*) exit 64 ;;
		esac ;;
	*) echo "неизвестно: $*" >&2; exit 64 ;;
esac
`

type updHost struct {
	t         *testing.T
	dir, fake string
	badPause  string
}

func newUpdHost(t *testing.T) *updHost {
	t.Helper()
	for _, c := range []string{"bash", "flock", "tar", "gzip", "timeout"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("нет %s", c)
		}
	}
	h := &updHost{t: t, dir: t.TempDir(), fake: t.TempDir(), badPause: "0"}
	for _, d := range []string{"update/in", "update/out", "update/state"} {
		h.must(os.MkdirAll(filepath.Join(h.dir, d), 0o700))
	}
	for _, d := range []string{"bin", "images", "broken", "data/plugins"} {
		h.must(os.MkdirAll(filepath.Join(h.fake, d), 0o700))
	}
	h.write(h.fake, "bin/docker", fakeDocker)
	h.must(os.Chmod(filepath.Join(h.fake, "bin/docker"), 0o700))
	for name, text := range map[string]string{
		"chown": "",
		// Права файла foreign менять нельзя: он принадлежит другому пользователю.
		"chmod": "for last; do :; done\nif [ \"$1\" = -R ]; then [ -z \"$(find \"$last\" -name foreign)\" ] || exit 1; fi\n" +
			"case \"$last\" in */foreign) exit 1 ;; esac\nexec env PATH=/usr/bin:/bin chmod \"$@\"\n",
		// Статус «идёт обновление» без журнала остался бы навсегда, если помощника прервать.
		"mv": "for last; do prev=${cur:-}; cur=$last; done\ncase \"$last\" in */status.json)\n" +
			"if grep -q '\"state\":\"running\"' \"$prev\" && [ ! -e \"$JOURNAL_FILE\" ]; then touch \"$FAKE/early\"; fi ;; esac\n" +
			"exec env PATH=/usr/bin:/bin mv \"$@\"\n",
	} {
		h.write(h.fake, "bin/"+name, "#!/usr/bin/env bash\n"+text)
		h.must(os.Chmod(filepath.Join(h.fake, "bin", name), 0o700))
	}
	h.write(h.fake, "bin/systemctl", "#!/usr/bin/env bash\necho \"$*\" >>\"$FAKE/systemctl\"\n")
	h.must(os.Chmod(filepath.Join(h.fake, "bin/systemctl"), 0o700))
	// Полный sync записывается вместе с фазой журнала на этот момент.
	h.write(h.fake, "bin/sync", "#!/usr/bin/env bash\n[ $# -gt 0 ] || echo \"sync $(cut -d' ' -f1 \"$JOURNAL_FILE\")\" >>\"$FAKE/log\"\n")
	h.must(os.Chmod(filepath.Join(h.fake, "bin/sync"), 0o700))
	h.image(updOld, updOld+" 1")
	h.image(updNew, updNew+" 1")
	h.write(h.fake, "running", updOld+"\n")
	h.write(h.fake, "data/vault.dat", "vault")
	h.write(h.fake, "data/data.db", "db")
	h.write(h.fake, "data/plugins/p.js", "js")
	h.write(h.dir, "docker-compose.yml", strings.Replace(composeTemplate, "{{IMAGE}}", updRepo+":"+updOld, 1))
	h.write(h.dir, "helper.sh", fmt.Sprintf("REPO='%s'\nINSTALL_DIR='%s'\nPROJECT='funpay-node'\n%s", updRepo, h.dir,
		strings.ReplaceAll(nodeUpdateScript, "\r\n", "\n")))
	return h
}

func (h *updHost) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *updHost) write(root, name, text string) {
	h.t.Helper()
	h.must(os.WriteFile(filepath.Join(root, name), []byte(text), 0o600))
}

func (h *updHost) read(root, name string) string {
	b, _ := os.ReadFile(filepath.Join(root, name))
	return string(b)
}

func (h *updHost) image(version, labels string) { h.write(h.fake, "images/"+version, labels+"\n") }

func (h *updHost) request(version string) {
	h.write(h.dir, "update/in/request", fmt.Sprintf("%s %d\n", version, time.Now().Unix()))
}

func (h *updHost) run() string {
	h.t.Helper()
	cmd := exec.Command("bash", "-c", `echo $$ >"$FAKE/pid"; exec bash "$0"`, filepath.Join(h.dir, "helper.sh"))
	cmd.Env = append(os.Environ(), "FAKE="+h.fake, "JOURNAL_FILE="+filepath.Join(h.dir, "update/state/journal"), "PATH="+filepath.Join(h.fake, "bin")+":"+os.Getenv("PATH"),
		"HEALTH_TRIES=8", "HEALTH_PAUSE=0.02", "SETTLE=0.02", "BAD_PAUSE="+h.badPause, "STUCK_PAUSE=0", "LOCK_WAIT=0.2", "RETRY_PAUSE=0.02")
	done := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer done.Stop()
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// check сверяет итог: версию работающей ноды и compose, состояние и шаг статуса, данные.
func (h *updHost) check(out, version, state, step string) {
	h.t.Helper()
	if got := strings.TrimSpace(h.read(h.fake, "running")); got != version {
		h.t.Errorf("работает %q, нужна %q", got, version)
	}
	if !strings.Contains(h.read(h.dir, "docker-compose.yml"), "    image: "+updRepo+":"+version+"\n") {
		h.t.Errorf("в compose не версия %s", version)
	}
	st := h.read(h.dir, "update/out/status.json")
	if !strings.Contains(st, `"state":"`+state+`","step":"`+step+`"`) {
		h.t.Errorf("статус %s, нужен %s/%s", st, state, step)
	}
	if h.read(h.fake, "data/vault.dat") != "vault" || h.read(h.fake, "data/data.db") != "db" || h.read(h.fake, "data/plugins/p.js") != "js" {
		h.t.Error("данные потеряны")
	}
	if _, err := os.Stat(filepath.Join(h.dir, "update/state/journal")); err == nil {
		h.t.Error("остался журнал")
	}
	if _, err := os.Stat(filepath.Join(h.fake, "early")); err == nil {
		h.t.Error("статус running записан раньше журнала")
	}
	if h.t.Failed() {
		h.t.Logf("вывод:\n%s\nоперации:\n%s", out, h.read(h.fake, "log"))
	}
}

func (h *updHost) backups() []string {
	m, _ := filepath.Glob(filepath.Join(h.dir, "backups", "*"))
	return m
}

func (h *updHost) ranNew() bool {
	_, err := os.Stat(filepath.Join(h.fake, "data/ran-"+updNew))
	return err == nil
}

func TestNodeUpdateSuccess(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.request(updNew)
	h.check(h.run(), updNew, "done", "start")
	b := h.backups()
	if len(b) != 1 || !strings.HasSuffix(b[0], "-"+updOld+".tar.gz") {
		t.Fatalf("копии: %v", b)
	}
	if fi, err := os.Stat(b[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("права копии: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(h.dir, "update/out/status.json")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("права статуса: %v %v", fi, err)
	}
	if h.read(h.fake, "log") != "pull\nstop\nbackup\nup-"+updNew+"\n" {
		t.Fatalf("порядок: %s", h.read(h.fake, "log"))
	}
}

// До остановки ноды: сбой не должен её задеть.
func TestNodeUpdateFailsBeforeStop(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(h *updHost){
		"загрузка":            func(h *updHost) { h.write(h.fake, "fail", "pull\n") },
		"нет версии":          func(h *updHost) { h.must(os.Remove(filepath.Join(h.fake, "images", updNew))) },
		"нет метки":           func(h *updHost) { h.image(updNew, updNew+" ") },
		"метка другой версии": func(h *updHost) { h.image(updNew, "0.9.9 1") },
		"та же версия":        func(h *updHost) { h.request(updOld) },
		"compose менял хозяин": func(h *updHost) {
			h.write(h.dir, "docker-compose.yml", h.read(h.dir, "docker-compose.yml")+"  x:\n    image: other:1\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.request(updNew)
			f(h)
			h.check(h.run(), updOld, "failed", "pull")
			if strings.Contains(h.read(h.fake, "log"), "stop") {
				t.Fatal("нода останавливалась")
			}
		})
	}
}

func TestNodeUpdateBackupFails(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"stop", "backup", "архив без vault.dat"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.write(h.fake, "fail", op+"\n")
			if op == "архив без vault.dat" {
				h.must(os.Rename(filepath.Join(h.fake, "data/vault.dat"), filepath.Join(h.fake, "vault.dat")))
			}
			h.request(updNew)
			out := h.run()
			if op == "архив без vault.dat" {
				h.must(os.Rename(filepath.Join(h.fake, "vault.dat"), filepath.Join(h.fake, "data/vault.dat")))
			}
			h.check(out, updOld, "failed", "backup")
			if h.ranNew() || len(h.backups()) != 0 {
				t.Fatalf("новая версия запускалась: %v, копии: %v", h.ranNew(), h.backups())
			}
		})
	}
}

// Новая версия не запустилась: возвращаются и прежняя версия, и данные, которые новая успела изменить.
func TestNodeUpdateRollsBackData(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"не становится здоровой", "не запускается"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			before := h.read(h.dir, "docker-compose.yml")
			if how == "не запускается" {
				h.write(h.fake, "fail", "up-"+updNew+"\n")
			} else {
				h.write(h.fake, "broken/"+updNew, "")
			}
			h.request(updNew)
			h.check(h.run(), updOld, "failed", "start")
			if h.ranNew() {
				t.Fatal("данные новой версии не откатились")
			}
			if h.read(h.dir, "docker-compose.yml") != before {
				t.Fatal("compose отличается от прежнего")
			}
		})
	}
}

// Данные вернуть не удалось: нода остаётся остановленной, копия цела.
func TestNodeUpdateRestoreFails(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "broken/"+updNew, "")
	h.write(h.fake, "fail", "restore\n")
	h.request(updNew)
	out := h.run()
	if h.read(h.fake, "running") != "" || len(h.backups()) != 1 {
		t.Fatalf("нода %q, копии %v\n%s", h.read(h.fake, "running"), h.backups(), out)
	}
	if st := h.read(h.dir, "update/out/status.json"); !strings.Contains(st, `"state":"failed","step":"rollback"`) {
		t.Fatalf("статус %s", st)
	}
	name := filepath.Base(h.backups()[0])
	if got := strings.TrimSpace(h.read(h.dir, "update/state/restore-failed")); got != name {
		t.Fatalf("restore-failed %q, копия %q", got, name)
	}
	// Хозяин запустил ноду вручную на неполных данных: обновления не идут, единственная хорошая копия остаётся.
	h.write(h.fake, "fail", "")
	h.write(h.fake, "running", updOld+"\n")
	h.write(h.fake, "log", "")
	h.request(updNew)
	h.run()
	if st := h.read(h.dir, "update/out/status.json"); !strings.Contains(st, `"state":"failed","step":"pull"`) || h.read(h.fake, "log") != "" {
		t.Fatalf("обновление на неполных данных: %s\n%s", st, h.read(h.fake, "log"))
	}
	if b := h.backups(); len(b) != 1 || filepath.Base(b[0]) != name {
		t.Fatalf("копии %v", b)
	}
}

// Копия испорчена, том не тронут: нода не остаётся выключенной.
func TestNodeUpdateBackupUnreadable(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.dir, "update/state/compose.prev", h.read(h.dir, "docker-compose.yml"))
	h.must(os.MkdirAll(filepath.Join(h.dir, "backups"), 0o700))
	name := "update-20270101T000000Z-" + updOld + ".tar.gz"
	h.write(h.dir, "backups/"+name, "мусор")
	h.write(h.dir, "update/state/journal", fmt.Sprintf("rollback %s %s 1 %s\n", updNew, updOld, name))
	h.check(h.run(), updOld, "failed", "rollback")
	if h.read(h.dir, "update/state/restore-failed") != "" {
		t.Fatal("данные не трогали, а ноду заблокировали")
	}
}

// Сбои Docker во время обновления (например, его перезапустило автообновление пакетов) не должны оставить ноду выключенной.
func TestNodeUpdateDockerOutage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, fail, once, outage string
		broken                   bool
		runs                     int
		version, state, step     string
	}{
		{"копия не удалась, up упал один раз", "backup", "up-" + updOld, "", false, 1, updOld, "failed", "backup"},
		{"up новой версии упал один раз", "", "up-" + updNew, "", false, 1, updNew, "done", "start"},
		{"Docker пропал ненадолго", "", "", "up-" + updNew + " 5", false, 1, updNew, "done", "start"},
		{"Docker пропал надолго при запуске", "", "", "up-" + updNew + " 45", false, 2, updNew, "done", "start"},
		{"Docker пропал надолго при откате", "", "", "restore 45", true, 2, updOld, "failed", "start"},
		{"после отката up упал один раз", "", "up-" + updOld, "", true, 1, updOld, "failed", "start"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			for name, text := range map[string]string{"fail": c.fail, "once": c.once, "outage": c.outage} {
				if text != "" {
					h.write(h.fake, name, text+"\n")
				}
			}
			if c.broken {
				h.write(h.fake, "broken/"+updNew, "")
			}
			h.request(updNew)
			out := ""
			for i := range c.runs {
				if i > 0 && h.read(h.dir, "update/state/journal") == "" {
					t.Fatalf("журнал удалён до конца обновления:\n%s", out)
				}
				out += h.run()
			}
			h.check(out, c.version, c.state, c.step)
			if h.read(h.dir, "update/state/restore-failed") != "" {
				t.Error("данные объявлены потерянными")
			}
		})
	}
}

// Прежняя версия не запускается: помощник пробует снова, но не бесконечно, иначе журнал не пустил бы установщик.
func TestNodeUpdateOldVersionRetries(t *testing.T) {
	t.Parallel()
	t.Run("нет места на диске", func(t *testing.T) { // счётчик не записать: повторяем, пока место не появится
		t.Parallel()
		h := newUpdHost(t)
		h.must(os.Mkdir(filepath.Join(h.dir, "update/state/attempts"), 0o700))
		h.write(h.fake, "fail", "up-"+updOld+"\n")
		h.write(h.dir, "update/state/compose.prev", h.read(h.dir, "docker-compose.yml"))
		h.write(h.dir, "update/state/journal", fmt.Sprintf("restored %s %s 1 -\n", updNew, updOld))
		for range 6 {
			h.run()
		}
		h.write(h.fake, "fail", "")
		h.check(h.run(), updOld, "failed", "start")
	})
	for _, runs := range []int{2, 5} {
		t.Run(fmt.Sprint(runs), func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.write(h.fake, "fail", "backup\nup-"+updOld+"\n")
			h.request(updNew)
			for range runs {
				h.run()
			}
			if left := h.read(h.dir, "update/state/journal") != ""; left != (runs == 2) {
				t.Fatalf("журнал после %d запусков: %v", runs, left)
			}
			if runs == 2 {
				h.write(h.fake, "fail", "")
				h.check(h.run(), updOld, "failed", "backup")
			}
		})
	}
}

// Запись «данные возвращены» появляется только после того, как данные сброшены на диск.
func TestNodeUpdateSyncsBeforeRestored(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "broken/"+updNew, "")
	h.request(updNew)
	h.check(h.run(), updOld, "failed", "start")
	if log := h.read(h.fake, "log"); !strings.HasSuffix(log, "restore\nsync rollback\nup-"+updOld+"\n") {
		t.Fatalf("порядок:\n%s", log)
	}
}

// installer запускает функцию установщика в подставном каталоге. Терминала нет, поэтому любой вопрос остаётся без ответа.
func (h *updHost) installer(call string) (string, error) {
	h.t.Helper()
	s := strings.ReplaceAll(nodeInstallScript, "\r\n", "\n")
	for from, to := range map[string]string{"/etc/systemd/system": h.fake + "/units", "/run/systemd/system": h.fake + "/run"} {
		s = strings.ReplaceAll(s, from, to)
	}
	for from, to := range map[string]string{"INSTALL_DIR='/opt/funpay-node'": "INSTALL_DIR='" + h.dir + "'", "\nmain \"$@\"": "\n" + call} {
		if strings.Count(s, from) != 1 {
			h.t.Fatalf("в установщике нет %q", from)
		}
		s = strings.Replace(s, from, to, 1)
	}
	h.write(h.fake, "install.sh", s)
	cmd := exec.Command("bash", filepath.Join(h.fake, "install.sh"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = append(os.Environ(), "FAKE="+h.fake, "JOURNAL_FILE="+filepath.Join(h.dir, "update/state/journal"),
		"PATH="+filepath.Join(h.fake, "bin")+":"+os.Getenv("PATH"), "HEALTH_TRIES=8", "HEALTH_PAUSE=0.02", "SETTLE=0.02", "BAD_PAUSE="+h.badPause, "STUCK_PAUSE=0", "LOCK_WAIT=0.2", "RETRY_PAUSE=0.02")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInstallerUpdateIdle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		prep func(h *updHost)
		ok   bool
	}{
		{"свободно", func(h *updHost) {}, true},
		{"первая установка", func(h *updHost) { h.must(os.RemoveAll(filepath.Join(h.dir, "update"))) }, true},
		{"обновление идёт", func(h *updHost) {
			f, err := os.Create(filepath.Join(h.dir, "update/state/lock"))
			h.must(err)
			h.must(syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
			h.t.Cleanup(func() { f.Close() })
		}, false},
		{"прервано, доводится до конца", func(h *updHost) {
			h.write(h.dir, "update/state/journal", fmt.Sprintf("pull %s %s 1 -\n", updNew, updOld))
		}, true},
		{"прервано, Docker не отвечает", func(h *updHost) {
			h.write(h.dir, "update/state/journal", fmt.Sprintf("pull %s %s 1 -\n", updNew, updOld))
			h.write(h.fake, "down", "100000\n")
		}, false},
		{"данные не вернулись", func(h *updHost) { h.write(h.dir, "update/state/restore-failed", "update-x.tar.gz\n") }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.must(os.Rename(filepath.Join(h.dir, "helper.sh"), filepath.Join(h.dir, "update/helper.sh")))
			c.prep(h)
			if out, err := h.installer("check_update_idle"); (err == nil) != c.ok {
				t.Fatalf("%v\n%s", err, out)
			}
			// На время установки запросы не принимаются, а если она не состоялась, кнопка в панели работает дальше.
			calls := h.read(h.fake, "systemctl")
			if c.name != "первая установка" && (!strings.Contains(calls, "stop funpay-node-update.path\n") ||
				!strings.HasSuffix(calls, "start funpay-node-update.path\n")) {
				t.Fatalf("вызовы systemctl:\n%s", calls)
			}
		})
	}
}

// Запросы прежней ноды убираются только после её остановки, ссылки при этом не раскрываются.
func TestInstallerClearsRequests(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	in := filepath.Join(h.dir, "update/in")
	h.write(h.fake, "fail", "stop\n")
	h.request(updOld)
	if _, err := h.installer("clear_requests"); err == nil || h.read(in, "request") == "" {
		t.Fatalf("нода не остановилась, а установка продолжилась: %v", err)
	}
	h.write(h.fake, "fail", "")
	h.must(os.MkdirAll(filepath.Join(in, "dir/sub"), 0o700))
	h.must(os.Symlink(filepath.Join(h.fake, "data"), filepath.Join(in, "dir/link")))
	if out, err := h.installer("clear_requests"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if e, _ := os.ReadDir(in); len(e) != 0 {
		t.Fatalf("осталось %v", e)
	}
	if h.read(h.fake, "data/vault.dat") != "vault" {
		t.Fatal("удаление ушло по ссылке")
	}
}

// Нода, развёрнутая вручную, хранит данные в другом томе: молча поставить рядом пустую нельзя.
func TestInstallerOtherNode(t *testing.T) {
	t.Parallel()
	for volumes, ok := range map[string]bool{"": true, "pg_data\n": true, "funpay-node_fpm-node-data\n": false, "x\nnode_fpm-data\n": false} {
		t.Run(volumes, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.write(h.fake, "volumes", volumes)
			out, err := h.installer("VOLUME=none\ncheck_previous")
			if (err == nil) != ok || !ok && !strings.Contains(out, "развёрнутая вручную") {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

// Питание пропало на каждом шаге: после загрузки сервера нода работает, данные целы.
func TestNodeUpdateInterrupted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		at            string
		broken        bool
		version, step string
	}{
		{"pull", false, updOld, "pull"},
		{"stop", false, updOld, "backup"},
		{"backup", false, updOld, "backup"},
		{"up-" + updNew, false, updNew, "start"},
		{"up-" + updNew, true, updOld, "start"},
		{"restore", true, updOld, "start"},
		{"up-" + updOld, true, updOld, "start"},
	} {
		t.Run(fmt.Sprintf("%s broken=%v", c.at, c.broken), func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			if c.broken {
				h.write(h.fake, "broken/"+updNew, "")
			}
			h.write(h.fake, "kill", c.at)
			h.request(updNew)
			out := h.run()
			if h.read(h.dir, "update/state/journal") == "" {
				t.Fatalf("помощник не прерван:\n%s", out)
			}
			if c.at == "up-"+updOld { // прежняя версия уже работала: её новые данные не откатываются
				h.write(h.fake, "data/after", "new")
			}
			out += h.run()
			state := "failed"
			if c.version == updNew {
				state = "done"
			}
			h.check(out, c.version, state, c.step)
			if h.ranNew() != (c.version == updNew) {
				t.Errorf("данные новой версии: %v", h.ranNew())
			}
			if c.at == "up-"+updOld && h.read(h.fake, "data/after") != "new" {
				t.Error("данные прежней версии откатились задним числом")
			}
		})
	}
}

// Каталог запросов доступен ноде, она считается взломанной.
func TestNodeUpdateBadRequests(t *testing.T) {
	t.Parallel()
	now := time.Now().Unix()
	secret := "SEKRET-0123"
	text := func(s string) func(h *updHost, p string) {
		return func(h *updHost, p string) { h.must(os.WriteFile(p, []byte(s), 0o600)) }
	}
	for name, f := range map[string]func(h *updHost, p string){
		"ссылка": func(h *updHost, p string) {
			h.write(h.fake, "secret", fmt.Sprintf("%s %d", updNew, now))
			h.must(os.Symlink(filepath.Join(h.fake, "secret"), p))
		},
		"пустой каталог": func(h *updHost, p string) { h.must(os.Mkdir(p, 0o700)) },
		"FIFO":           func(h *updHost, p string) { h.must(syscall.Mkfifo(p, 0o600)) },
		"каталог":        func(h *updHost, p string) { h.must(os.MkdirAll(filepath.Join(p, "a/b"), 0o700)) },
		"длинный":        text(updNew + " " + fmt.Sprint(now) + strings.Repeat("\n", 200) + "x"),
		"пустой":         text(""),
		"инъекция":       text(fmt.Sprintf("$(touch${IFS}%s) %d", secret, now)),
		"чужой образ":    text(fmt.Sprintf("evil/image:1.0.0 %d", now)),
		"кавычка":        text(fmt.Sprintf("0.3.1\",\"x\":\"%s %d", secret, now)),
		"просрочен":      text(fmt.Sprintf("%s %d", updNew, now-700)),
		"из будущего":    text(fmt.Sprintf("%s %d", updNew, now+700)),
		"время не число": text(updNew + " a[$(touch " + secret + ")]"),
		"тег":            text(fmt.Sprintf("latest %d", now)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			p := filepath.Join(h.dir, "update/in/request")
			f(h, p)
			out := h.run()
			// Каталог остаётся: удалять рекурсивно от root там, где пишет нода, опасно. Его уберёт установщик.
			if _, err := os.Lstat(p); err == nil && name != "каталог" {
				t.Error("запрос не убран: systemd запускал бы помощника без конца")
			}
			if h.read(h.fake, "log") != "" || h.read(h.dir, "update/out/status.json") != "" {
				t.Errorf("запрос выполнен:\n%s", out)
			}
			if strings.Contains(out, secret) {
				t.Errorf("содержимое запроса в журнале:\n%s", out)
			}
			if strings.TrimSpace(h.read(h.fake, "running")) != updOld {
				t.Error("нода задета")
			}
		})
	}
}

// Прежняя (возможно, взломанная) нода во время загрузки кладёт запрос на свою версию: он не должен отменить обновление.
func TestNodeUpdateDropsOldRequests(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "inject-pull", fmt.Sprintf("%s %d\n", updOld, time.Now().Unix()))
	h.must(os.MkdirAll(filepath.Join(h.dir, "update/in/request.tmp/x"), 0o700))
	h.request(updNew)
	out := h.run()
	out += h.run()
	h.check(out, updNew, "done", "start")
	if e, _ := os.ReadDir(filepath.Join(h.dir, "update/in")); len(e) != 0 {
		t.Fatalf("в каталоге запросов осталось %v", e)
	}
}

// Каталоги без права записи не мешают вернуть данные.
func TestNodeUpdateRollbackReadonlyDirs(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	ro := filepath.Join(h.fake, "data/plugins/ro")
	h.must(os.Mkdir(ro, 0o700))
	h.write(ro, "f", "x")
	closed := filepath.Join(ro, "closed")
	h.must(os.Mkdir(closed, 0o700))
	h.write(closed, "g", "y")
	h.must(os.Chmod(filepath.Join(closed, "g"), 0))
	h.must(os.Chmod(closed, 0))
	h.must(os.Chmod(ro, 0o555))
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700); _ = os.Chmod(closed, 0o700) })
	h.write(h.fake, "broken/"+updNew, "")
	h.request(updNew)
	h.check(h.run(), updOld, "failed", "start")
	if h.read(ro, "f") != "x" || h.read(closed, "g") != "y" || h.read(h.dir, "update/state/restore-failed") != "" {
		t.Fatal("данные не вернулись")
	}
}

// Пауза есть после каждого запуска (иначе нода упёрла бы службу в лимит systemd), но блокировку в это время помощник не держит:
// иначе поток запросов не пустил бы установщик.
func TestNodeUpdatePause(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.badPause = "2"
	h.write(h.dir, "update/in/request", "мусор")
	done := make(chan string, 1)
	go func() { done <- h.run() }()
	for end := time.Now().Add(1500 * time.Millisecond); h.read(h.dir, "update/in/request") != "" && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond)
	select {
	case out := <-done:
		t.Fatalf("нет паузы:\n%s", out)
	default:
	}
	f, err := os.OpenFile(filepath.Join(h.dir, "update/state/lock"), os.O_CREATE|os.O_RDWR, 0o600)
	h.must(err)
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("блокировка занята во время паузы: %v", err)
	}
	f.Close()
	<-done
	h.badPause = "0.5"
	start := time.Now()
	h.run()
	if time.Since(start) < 500*time.Millisecond {
		t.Error("запуск без запроса закончился без паузы")
	}
}

// Возврат данных прерван, а фаза rollback в журнал не записалась: на неполных данных ничего не запускается.
func TestNodeUpdateInterruptedWithoutPhase(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "broken/"+updNew, "")
	h.write(h.fake, "kill", "restore")
	h.request(updNew)
	out := h.run()
	j := h.read(h.dir, "update/state/journal")
	if !strings.HasPrefix(j, "rollback ") {
		t.Fatalf("журнал %q\n%s", j, out)
	}
	h.write(h.dir, "update/state/journal", "switch "+strings.TrimPrefix(j, "rollback "))
	h.must(os.Remove(filepath.Join(h.fake, "broken", updNew))) // теперь новая версия «запустилась» бы и без vault.dat
	out += h.run()
	h.check(out, updOld, "failed", "start")
}

// Журнал испорчен посреди возврата данных: обновления и установка не идут, пока данные не восстановят.
func TestNodeUpdateBadJournalWhileRestoring(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "broken/"+updNew, "")
	h.write(h.fake, "kill", "restore")
	h.request(updNew)
	h.run()
	h.write(h.dir, "update/state/journal", "мусор")
	h.write(h.fake, "log", "")
	h.request(updNew)
	out := h.run()
	if h.read(h.fake, "log") != "" || h.read(h.fake, "running") != "" {
		t.Fatalf("нода запущена на неполных данных:\n%s\n%s", out, h.read(h.fake, "log"))
	}
	if got := strings.TrimSpace(h.read(h.dir, "update/state/restore-failed")); len(h.backups()) != 1 || got != filepath.Base(h.backups()[0]) {
		t.Fatalf("restore-failed %q, копии %v", got, h.backups())
	}
}

// Взломанная нода накопила в state много каталогов: они убираются, а не ломают команду слишком длинным списком аргументов.
func TestNodeUpdateManyLeftovers(t *testing.T) {
	t.Parallel()
	const small = "ulimit -Ss 512\n" // список аргументов — не больше 128 КБ
	fill := func(h *updHost) {
		for i := range 800 {
			h.must(os.MkdirAll(filepath.Join(h.dir, "update/state", fmt.Sprintf("req.%0200d", i), "request/x"), 0o700))
		}
	}
	left := func(h *updHost) int {
		m, _ := filepath.Glob(filepath.Join(h.dir, "update/state/req.*"))
		return len(m)
	}
	h := newUpdHost(t)
	fill(h)
	if out, err := h.installer(small + "clear_requests"); err != nil || left(h) != 0 {
		t.Errorf("установщик: %v, осталось %d\n%s", err, left(h), out)
	}
	h = newUpdHost(t)
	fill(h)
	h.write(h.dir, "helper.sh", small+h.read(h.dir, "helper.sh"))
	h.request(updNew)
	h.check(h.run(), updNew, "done", "start")
	if left(h) != 0 {
		t.Errorf("помощник: осталось %d", left(h))
	}
}

// PathExists идёт по ссылке, и нода узнавала бы, какие пути есть на сервере.
func TestInstallerPathUnit(t *testing.T) {
	if !strings.Contains(nodeInstallScript, "\t\tPathExistsGlob=$UPDATE_DIR/in/request") || strings.Contains(nodeInstallScript, "PathExists=") {
		t.Fatal("юнит следит за запросом по ссылке")
	}
}

// Чужой файл в томе не мешает обновлению, а чужой каталог при откате было бы не удалить: такое обновление не начинается.
func TestNodeUpdateForeignFiles(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.fake, "data/foreign", "root")
	h.request(updNew)
	h.check(h.run(), updNew, "done", "start")

	h = newUpdHost(t)
	h.write(h.fake, "uid", "4242")
	h.request(updNew)
	h.check(h.run(), updOld, "failed", "backup")
	if h.ranNew() || len(h.backups()) != 0 {
		t.Fatalf("новая версия запускалась: %v, копии: %v", h.ranNew(), h.backups())
	}
}

// Установка сорвалась после остановки ноды: нода запускается снова, но только если работала до установки.
func TestInstallerRestartsNode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		after   string
		running bool
	}{
		"ошибка":            {"die тест", true},
		"обрыв SSH":         {"kill -HUP $$\nsleep 5", true},
		"Ctrl+C":            {"kill -INT $$\nsleep 5", true},
		"не работала и так": {"die тест", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			want := updOld
			if !c.running {
				h.must(os.Remove(filepath.Join(h.fake, "running")))
				want = ""
			}
			out, err := h.installer("clear_requests\n[ ! -e \"$FAKE/running\" ] || exit 9\n" + c.after)
			if got := strings.TrimSpace(h.read(h.fake, "running")); err == nil || got != want {
				t.Fatalf("%v, работает %q, нужно %q\n%s", err, got, want, out)
			}
		})
	}
}

func TestInstallerHelper(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		image                string
		first, noSystemd, ok bool
	}{
		"обновление":          {updRepo + ":" + updOld, false, false, true},
		"первая установка":    {updRepo + ":" + updOld, true, false, true},
		"образ из исходников": {"funpay-manager-node:latest", false, false, false},
		"нет systemd":         {updRepo + ":" + updOld, false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newUpdHost(t)
			h.must(os.Mkdir(filepath.Join(h.fake, "units"), 0o700))
			if !c.noSystemd {
				h.must(os.Mkdir(filepath.Join(h.fake, "run"), 0o700))
			}
			if c.first { // контейнеров ещё нет, остановка завершилась бы ошибкой
				h.must(os.RemoveAll(filepath.Join(h.dir, "update")))
				h.write(h.fake, "none", "")
			} else { // помощник от прошлой установки и запрос прежней ноды
				h.request(updOld)
				h.write(h.dir, "update/helper.sh", "old")
				h.write(h.dir, "update/out/helper", "1\n")
				h.write(h.dir, "update/out/status.json", "{}")
				h.write(h.fake, "units/funpay-node-update.path", "old")
				h.write(h.fake, "units/funpay-node-update.service", "old")
			}
			if out, err := h.installer("NODE_IMAGE='" + c.image + "'\ninstall_helper"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			modes := map[string]os.FileMode{"update": 0o700, "update/in": 0o700, "update/out": 0o755, "update/state": 0o700}
			if c.ok {
				modes["update/helper.sh"], modes["update/out/helper"] = 0o700, 0o644
			}
			for p, m := range modes {
				if fi, err := os.Stat(filepath.Join(h.dir, p)); err != nil || fi.Mode().Perm() != m {
					t.Errorf("%s: %v %v, нужно %v", p, fi, err, m)
				}
			}
			if e, _ := os.ReadDir(filepath.Join(h.dir, "update/in")); len(e) != 0 || h.read(h.dir, "update/out/status.json") != "" {
				t.Errorf("остались запрос или статус прежней ноды: %v", e)
			}
			path, service := h.read(h.fake, "units/funpay-node-update.path"), h.read(h.fake, "units/funpay-node-update.service")
			helper, calls := h.read(h.dir, "update/helper.sh"), h.read(h.fake, "systemctl")
			if !c.ok {
				if path+service+helper+h.read(h.dir, "update/out/helper") != "" || !strings.Contains(calls, "disable --now funpay-node-update.path") {
					t.Fatalf("помощник не снят:\n%s", calls)
				}
				return
			}
			if !strings.HasPrefix(helper, "REPO='"+updRepo+"'\nINSTALL_DIR='"+h.dir+"'\nPROJECT='funpay-node'\n") {
				t.Errorf("начало помощника: %.200q", helper)
			}
			if !strings.Contains(path, "\nPathExistsGlob="+h.dir+"/update/in/request\n") ||
				!strings.Contains(service, "\nExecStart=/bin/bash "+h.dir+"/update/helper.sh\n") || !strings.Contains(service, "\nRestart=on-failure\n") {
				t.Errorf("юниты:\n%s\n%s", path, service)
			}
			if !strings.HasSuffix(calls, "enable funpay-node-update.service\nenable --now funpay-node-update.path\n") {
				t.Errorf("вызовы systemctl:\n%s", calls)
			}
		})
	}
}

func TestNodeUpdateKeepsTwoBackups(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.must(os.MkdirAll(filepath.Join(h.dir, "backups"), 0o700))
	for _, n := range []string{"update-20260101T000000Z-0.1.0.tar.gz", "update-20260201T000000Z-0.2.0.tar.gz", "node-data-mine.tar.gz"} {
		h.write(h.dir, "backups/"+n, "x")
	}
	h.request(updNew)
	h.check(h.run(), updNew, "done", "start")
	got := strings.Join(h.backups(), "\n")
	if len(h.backups()) != 3 || strings.Contains(got, "0.1.0") || !strings.Contains(got, "0.2.0") || !strings.Contains(got, "node-data-mine") {
		t.Fatalf("копии:\n%s", got)
	}
}

// Повреждённый журнал не выполняется: имена из него попали бы в пути.
func TestNodeUpdateBadJournal(t *testing.T) {
	t.Parallel()
	h := newUpdHost(t)
	h.write(h.dir, "update/state/journal", "rollback ../../x 1 2 update-../../etc.tar.gz\n")
	out := h.run()
	if h.read(h.fake, "log") != "" || h.read(h.dir, "update/state/journal.bad") == "" {
		t.Fatalf("повреждённый журнал выполнен:\n%s", out)
	}
}

// Шаблон версии в помощнике и в протоколе должен быть одним и тем же.
func TestNodeUpdateVersionPattern(t *testing.T) {
	m := regexp.MustCompile(`(?m)^VERSION_RE="(.+)"\r?$`).FindStringSubmatch(nodeUpdateScript)
	if m == nil {
		t.Fatal("нет VERSION_RE")
	}
	if !strings.Contains(m[1], `(-[0-9A-Za-z-]+(\\.[0-9A-Za-z-]+)*)?`) {
		t.Fatalf("шаблон изменился: %s", m[1])
	}
}
