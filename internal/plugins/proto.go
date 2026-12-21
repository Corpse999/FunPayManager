package plugins

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Протокол родитель <-> процесс плагина: одна JSON-строка на сообщение через stdin/stdout.
//
//	запрос:        {"id":N,"m":"метод","p":{...}}   (ответ ожидается)
//	уведомление:   {"m":"метод","p":{...}}          (ответа нет)
//	ответ:         {"re":N,"p":{...}} или {"re":N,"e":"текст ошибки"}
//
// Родитель -> ребёнок: init, event, renderTab, tabAction, settings, ping, shutdown.
// Ребёнок -> родитель: accounts.list, chats.send, chats.list, orders.review, orders.replyReview, lots.list, kv.get/set/delete/keys,
// log, subscribe, ui.registerTab, ui.notify, ui.refresh.

const (
	// HostFlag — аргумент командной строки, включающий режим хоста плагина (см. MaybeRunHost).
	HostFlag = "--fpm-plugin-host"
	// maxLine — максимальная длина одной строки протокола.
	maxLine = 4 << 20
)

var errLineTooLong = errors.New("слишком длинная строка протокола")

type msg struct {
	ID int64           `json:"id,omitempty"`
	Re int64           `json:"re,omitempty"`
	M  string          `json:"m,omitempty"`
	P  json.RawMessage `json:"p,omitempty"`
	E  string          `json:"e,omitempty"`
}

type initMsg struct {
	Manifest  Manifest       `json:"manifest"`
	Root      string         `json:"root"`
	Settings  map[string]any `json:"settings"`
	TimeoutMs int64          `json:"timeout_ms"`
	QueueSize int            `json:"queue_size"`
	// MemoryLimit — лимит памяти процесса (байт); хост сам ограничивает себя до выполнения кода плагина.
	MemoryLimit int64 `json:"memory_limit,omitempty"`
	// Только для тестов: родитель в продакшене их не заполняет.
	TestAllowLoopback bool   `json:"test_allow_loopback,omitempty"`
	TestRootPEM       string `json:"test_root_pem,omitempty"`
}

// encodeMsg сериализует сообщение в строку (с '\n') и проверяет лимит длины.
func encodeMsg(m msg) ([]byte, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(b)+1 > maxLine {
		return nil, errLineTooLong
	}
	return append(b, '\n'), nil
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) writeLine(b []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.w.Write(b)
	return err
}

// readLines читает строки, не допуская строк длиннее max (возвращает errLineTooLong).
// fn вызывается для каждой непустой строки; ошибка fn прекращает чтение.
func readLines(r io.Reader, max int, fn func(line []byte) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(buf)+len(chunk) > max+1 {
			return errLineTooLong
		}
		buf = append(buf, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return err
		}
		line := bytes.TrimSpace(buf)
		if len(buf) > max+1 {
			return errLineTooLong
		}
		if len(line) > 0 {
			if ferr := fn(line); ferr != nil {
				return ferr
			}
		}
		buf = buf[:0]
	}
}

func decodeMsg(line []byte) (msg, error) {
	var m msg
	if err := json.Unmarshal(line, &m); err != nil {
		return m, fmt.Errorf("некорректное сообщение: %w", err)
	}
	// При повторном ключе "p" RawMessage переиспользует прежний буфер: длина мала, а в памяти держится вся строка.
	// Копия нужна, чтобы лимиты по len(m.P) соответствовали занятой памяти.
	m.P = bytes.Clone(m.P)
	return m, nil
}
