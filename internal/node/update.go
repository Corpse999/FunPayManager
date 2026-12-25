package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"funpay-manager/internal/nodeapi"
)

// Обновление ноды из панели. Нода работает в контейнере без доступа к Docker и сама себя обновить не может:
// она кладёт файл-запрос «<версия> <unix-время>» в in/request, а версию меняет помощник на сервере
// (internal/panel/node-update.sh). Он пишет ход в out/status.json; out смонтирован только для чтения.
const (
	updatePickup   = 90 * time.Second // помощник берёт запрос сразу; дольше — он не работает
	updateTaken    = 10 * time.Minute // запрос взят, но статуса нет: столько ждём, прежде чем сообщить о сбое
	updateStale    = time.Hour        // работающая нода видит «идёт обновление» не дольше загрузки образа
	maxUpdateFile  = 4 << 10
	maxUpdateError = 500
)

var (
	errUpdateHelper = errors.New("на сервере не установлен помощник обновления: один раз запустите на нём команду установки из панели")
	errUpdateBusy   = errors.New("обновление ноды уже идёт")
)

type updates struct {
	dir string

	mu      sync.Mutex
	pending string // версия из переданного запроса; пусто — запроса нет или помощник уже ответил
	sentAt  time.Time
	failed  *nodeapi.UpdateStatus // помощник не ответил на последний запрос
	now     func() time.Time      // в тестах подменяется
}

func (u *updates) clock() time.Time {
	if u.now != nil {
		return u.now()
	}
	return time.Now()
}

func (u *updates) requestPath() string { return filepath.Join(u.dir, "in", "request") }

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxUpdateFile+1))
	if err == nil && len(b) > maxUpdateFile {
		err = errors.New("файл слишком большой")
	}
	return b, err
}

// helperStatus — status.json помощника; время в секундах.
type helperStatus struct {
	State       string `json:"state"`
	Step        string `json:"step"`
	Version     string `json:"version"`
	From        string `json:"from"`
	Error       string `json:"error"`
	RequestedAt int64  `json:"requested_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

func (u *updates) helper() (helperStatus, bool) {
	var st helperStatus
	b, err := readSmall(filepath.Join(u.dir, "out", "status.json"))
	if err != nil || json.Unmarshal(b, &st) != nil {
		return helperStatus{}, false
	}
	switch st.State {
	case nodeapi.UpdateRunning, nodeapi.UpdateDone, nodeapi.UpdateFailed:
	default:
		return helperStatus{}, false
	}
	if r := []rune(st.Error); len(r) > maxUpdateError {
		st.Error = string(r[:maxUpdateError])
	}
	return st, true
}

func (u *updates) status() nodeapi.UpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.statusLocked()
}

func (u *updates) statusLocked() nodeapi.UpdateStatus {
	out := nodeapi.UpdateStatus{Current: nodeapi.Version, State: nodeapi.UpdateIdle}
	if b, err := readSmall(filepath.Join(u.dir, "out", "helper")); err != nil || strings.TrimSpace(string(b)) == "" {
		out.Reason = errUpdateHelper.Error()
		return out
	}
	out.Supported = true
	now := u.clock()
	st, ok := u.helper()

	if ok && !u.sentAt.IsZero() && st.RequestedAt == u.sentAt.Unix() {
		u.pending, u.failed = "", nil // помощник взял запрос (пусть и с опозданием), дальше — его статус
	}
	if u.pending != "" {
		waited := now.Sub(u.sentAt)
		taken := false
		if waited >= updatePickup {
			// Запрос убираем: иначе он сработал бы неожиданно, когда помощник заработает.
			err := os.Remove(u.requestPath())
			taken = errors.Is(err, fs.ErrNotExist)
			if err != nil && !taken {
				log.Printf("node: не удалось убрать запрос на обновление: %v", err)
			}
		}
		if waited < updatePickup || taken && waited < updateTaken {
			out.State, out.Version, out.From, out.UpdatedAt = nodeapi.UpdateWaiting, u.pending, nodeapi.Version, u.sentAt.UnixMilli()
			return out
		}
		u.failed = &nodeapi.UpdateStatus{Supported: true, Current: nodeapi.Version, State: nodeapi.UpdateFailed, Step: "pull",
			Version: u.pending, From: nodeapi.Version, UpdatedAt: now.UnixMilli(),
			Error: "Помощник обновления на сервере не ответил. Запустите на сервере команду установки из панели."}
		u.pending = ""
	}
	if u.failed != nil {
		return *u.failed
	}
	if !ok {
		return out
	}
	out.State, out.Step, out.Version, out.From, out.Error = st.State, st.Step, st.Version, st.From, st.Error
	out.UpdatedAt = st.UpdatedAt * 1000
	if st.State == nodeapi.UpdateRunning && now.Sub(time.Unix(st.UpdatedAt, 0)) > updateStale {
		out.State, out.Error = nodeapi.UpdateFailed, "Обновление прервалось. Нода работает, попробуйте ещё раз."
	}
	return out
}

// request передаёт помощнику номер версии. Откуда брать образ, решает он сам.
func (u *updates) request(version string) error {
	if !nodeapi.ValidVersion(version) {
		return errors.New("некорректный номер версии")
	}
	if version == nodeapi.Version {
		return errors.New("эта версия уже установлена")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.statusLocked()
	if !st.Supported {
		return errUpdateHelper
	}
	if st.State == nodeapi.UpdateWaiting || st.State == nodeapi.UpdateRunning {
		return errUpdateBusy
	}
	now := u.clock()
	if err := writeRequest(u.requestPath(), fmt.Sprintf("%s %d\n", version, now.Unix())); err != nil {
		log.Printf("node: запрос на обновление не записан: %v", err)
		return errors.New("не удалось передать запрос помощнику обновления: запустите на сервере команду установки из панели")
	}
	u.pending, u.sentAt, u.failed = version, now, nil
	log.Printf("запрошено обновление ноды до версии %s", version)
	return nil
}

// writeRequest создаёт файл заново: на месте временного или самого запроса прежняя нода могла оставить ссылку или каталог.
func writeRequest(path, text string) error {
	tmp := path + ".tmp"
	for _, p := range []string{tmp, path} {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
