// Package store — локальное SQLite-хранилище (kv плагинов, шаблоны ответов, журнал).
// Секреты сюда не пишутся.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // драйвер "sqlite"
)

const (
	// EventLogLimit — сколько записей приложения хранит журнал (у плагинов свои лимиты).
	EventLogLimit = 5000
	// PluginLogLimit — сколько записей журнала (source "plugin:<id>") суммарно могут занимать плагины.
	PluginLogLimit     = 2000
	PluginSourcePrefix = "plugin:"
	// ActionSourcePrefix — источник записей о действиях плагинов от имени аккаунтов ("action:<id>"). Их пишет
	// приложение, а не плагин; лимит у них свой, поэтому сообщениями плагина их не вытеснить.
	ActionSourcePrefix = "action:"
	ActionLogLimit     = 1000
)

var ErrNotFound = errors.New("store: не найдено")

type Store struct {
	db *sql.DB
}

type Template struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type LogEntry struct {
	ID        int64     `json:"id"`
	TS        time.Time `json:"ts"`
	AccountID string    `json:"account_id"`
	Level     string    `json:"level"`
	Source    string    `json:"source"`
	Message   string    `json:"message"`
}

var migrations = []string{
	`CREATE TABLE plugin_kv (
		plugin_id TEXT NOT NULL,
		key TEXT NOT NULL,
		value TEXT NOT NULL,
		PRIMARY KEY (plugin_id, key)
	);
	CREATE TABLE reply_templates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL,
		text TEXT NOT NULL,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE event_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ts INTEGER NOT NULL,
		account_id TEXT NOT NULL DEFAULT '',
		level TEXT NOT NULL,
		source TEXT NOT NULL,
		message TEXT NOT NULL
	);`,
}

// Open открывает (создаёт) БД по пути и применяет миграции.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Одно соединение: сериализует записи, pragma действуют на всё соединение.
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000", "PRAGMA synchronous=NORMAL"} {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: %s: %w", p, err)
		}
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// Для обрезки журнала при каждой записи. Не миграция: версия схемы не меняется, прежняя версия ноды откроет БД.
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS event_log_source ON event_log(source)"); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: индекс журнала: %w", err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return err
	}
	if ver > len(migrations) {
		return fmt.Errorf("store: версия БД %d новее поддерживаемой %d", ver, len(migrations))
	}
	for i := ver; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: миграция %d: %w", i+1, err)
		}
		// PRAGMA не параметризуется; значение — наша целочисленная константа.
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// UserVersion возвращает текущую версию схемы.
func (s *Store) UserVersion() (int, error) {
	var v int
	err := s.db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// ---- plugin_kv ----

func (s *Store) KVGet(pluginID, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow("SELECT value FROM plugin_kv WHERE plugin_id=? AND key=?", pluginID, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) KVSet(pluginID, key, value string) error {
	_, err := s.db.Exec(`INSERT INTO plugin_kv(plugin_id,key,value) VALUES(?,?,?)
		ON CONFLICT(plugin_id,key) DO UPDATE SET value=excluded.value`, pluginID, key, value)
	return err
}

func (s *Store) KVDelete(pluginID, key string) error {
	_, err := s.db.Exec("DELETE FROM plugin_kv WHERE plugin_id=? AND key=?", pluginID, key)
	return err
}

// KVPurge одной транзакцией удаляет все ключи pluginID и перечисленные пары (plugin_id, key):
// либо удаляется всё, либо ничего.
func (s *Store) KVPurge(pluginID string, pairs ...[2]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM plugin_kv WHERE plugin_id=?", pluginID); err != nil {
		return err
	}
	for _, p := range pairs {
		if _, err := tx.Exec("DELETE FROM plugin_kv WHERE plugin_id=? AND key=?", p[0], p[1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) KVKeys(pluginID string) ([]string, error) {
	rows, err := s.db.Query("SELECT key FROM plugin_kv WHERE plugin_id=? ORDER BY key", pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) KVCount(pluginID string) (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM plugin_kv WHERE plugin_id=?", pluginID).Scan(&n)
	return n, err
}

// KVSetLimited атомарно записывает значение, не допуская превышения maxKeys
// (обновление существующего ключа всегда разрешено).
func (s *Store) KVSetLimited(pluginID, key, value string, maxKeys int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM plugin_kv WHERE plugin_id=? AND key=?", pluginID, key).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM plugin_kv WHERE plugin_id=?", pluginID).Scan(&n); err != nil {
			return err
		}
		if n >= maxKeys {
			return fmt.Errorf("store: превышен лимит ключей (%d)", maxKeys)
		}
	}
	if _, err := tx.Exec(`INSERT INTO plugin_kv(plugin_id,key,value) VALUES(?,?,?)
		ON CONFLICT(plugin_id,key) DO UPDATE SET value=excluded.value`, pluginID, key, value); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- reply_templates ----

func (s *Store) AddTemplate(title, text string) (Template, error) {
	now := time.Now()
	res, err := s.db.Exec("INSERT INTO reply_templates(title,text,created_at) VALUES(?,?,?)", title, text, now.Unix())
	if err != nil {
		return Template{}, err
	}
	id, _ := res.LastInsertId()
	return Template{ID: id, Title: title, Text: text, CreatedAt: time.Unix(now.Unix(), 0)}, nil
}

func (s *Store) UpdateTemplate(id int64, title, text string) error {
	res, err := s.db.Exec("UPDATE reply_templates SET title=?, text=? WHERE id=?", title, text, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteTemplate(id int64) error {
	res, err := s.db.Exec("DELETE FROM reply_templates WHERE id=?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListTemplates() ([]Template, error) {
	rows, err := s.db.Query("SELECT id,title,text,created_at FROM reply_templates ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		var t Template
		var ts int64
		if err := rows.Scan(&t.ID, &t.Title, &t.Text, &ts); err != nil {
			return nil, err
		}
		t.CreatedAt = time.Unix(ts, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---- event_log ----

// AppendLog добавляет запись и обрезает журнал до лимита записей этого вида.
func (s *Store) AppendLog(accountID, level, source, message string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("INSERT INTO event_log(ts,account_id,level,source,message) VALUES(?,?,?,?,?)",
		time.Now().UnixMilli(), accountID, level, source, message)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	// У сообщений плагинов, записей об их действиях и записей приложения отдельные лимиты: одни не вытесняют другие.
	switch {
	case strings.HasPrefix(source, PluginSourcePrefix):
		err = trimGroup(tx, PluginSourcePrefix, PluginLogLimit)
	case strings.HasPrefix(source, ActionSourcePrefix):
		err = trimGroup(tx, ActionSourcePrefix, ActionLogLimit)
	default:
		err = trimApp(tx, EventLogLimit)
	}
	if err != nil {
		return err
	}
	_ = id
	return tx.Commit()
}

// trimGroup оставляет не больше limit записей с источниками prefix*. Лишние удаляются у источника, у которого
// записей больше всего: шумный плагин вытесняет собственные старые записи, а не записи других плагинов.
func trimGroup(tx *sql.Tx, prefix string, limit int) error {
	end := prefix[:len(prefix)-1] + ";" // ';' следует за ':' — диапазон prefix <= source < end идёт по индексу
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM event_log WHERE source>=? AND source<?", prefix, end).Scan(&n); err != nil {
		return err
	}
	if n <= limit {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM event_log WHERE id IN (SELECT id FROM event_log WHERE source=
		(SELECT source FROM event_log WHERE source>=? AND source<? GROUP BY source ORDER BY COUNT(*) DESC LIMIT 1)
		ORDER BY id LIMIT ?)`, prefix, end, n-limit)
	return err
}

// trimApp оставляет не больше limit записей приложения (всех, кроме plugin: и action:). Подсчёт идёт по индексу,
// таблица читается, только когда есть что удалять, и только с начала.
func trimApp(tx *sql.Tx, limit int) error {
	const app = "NOT (source>='plugin:' AND source<'plugin;') AND NOT (source>='action:' AND source<'action;')"
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM event_log WHERE " + app).Scan(&n); err != nil {
		return err
	}
	if n <= limit {
		return nil
	}
	_, err := tx.Exec("DELETE FROM event_log WHERE id IN (SELECT id FROM event_log WHERE "+app+" ORDER BY id LIMIT ?)", n-limit)
	return err
}

// LogGroup — группа записи для FairPick: у каждого плагина свои группы сообщений и действий, у приложения одна общая.
func LogGroup(source string) string {
	if strings.HasPrefix(source, PluginSourcePrefix) || strings.HasPrefix(source, ActionSourcePrefix) {
		return source
	}
	return ""
}

// FairPick выбирает limit записей из списка «новые первыми» (groups — группа каждой записи) и возвращает их
// индексы по возрастанию. Места делятся между группами поровну, неиспользованное достаётся остальным: группа,
// в которой записей много, не скрывает записи других.
func FairPick(groups []string, limit int) []int {
	idx, rank, seen := make([]int, len(groups)), make([]int, len(groups)), map[string]int{}
	for i, g := range groups {
		idx[i], rank[i] = i, seen[g]
		seen[g]++
	}
	if len(idx) > limit {
		sort.SliceStable(idx, func(a, b int) bool { return rank[idx[a]] < rank[idx[b]] })
		idx = idx[:limit]
		sort.Ints(idx)
	}
	return idx
}

// maxShownMessage — сколько символов сообщения отдаётся: в старых журналах есть записи на мегабайты.
const maxShownMessage = 2000

// RecentLogs возвращает последние записи, не больше limit (новые первыми). Если записей больше, места делятся
// между приложением и плагинами (FairPick): плагин не может скрыть шумом ни свои действия, ни чужие записи.
func (s *Store) RecentLogs(limit int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = EventLogLimit + PluginLogLimit + ActionLogLimit
	}
	ids, err := s.pickLogs(limit)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id,ts,account_id,level,source,substr(message,1,?) FROM event_log
		WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id DESC`, maxShownMessage, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogEntry{}
	for rows.Next() {
		var e LogEntry
		var ts int64
		if err := rows.Scan(&e.ID, &ts, &e.AccountID, &e.Level, &e.Source, &e.Message); err != nil {
			return nil, err
		}
		e.TS = time.UnixMilli(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// pickLogs возвращает JSON-массив id записей для RecentLogs.
func (s *Store) pickLogs(limit int) (string, error) {
	rows, err := s.db.Query("SELECT id,source FROM event_log INDEXED BY event_log_source ORDER BY +id DESC")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []int64
	var groups []string
	for rows.Next() {
		var id int64
		var source string
		if err := rows.Scan(&id, &source); err != nil {
			return "", err
		}
		ids, groups = append(ids, id), append(groups, LogGroup(source))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	picked := []int64{}
	for _, i := range FairPick(groups, limit) {
		picked = append(picked, ids[i])
	}
	b, err := json.Marshal(picked)
	return string(b), err
}

// ClearLogs удаляет все записи журнала.
func (s *Store) ClearLogs() error {
	_, err := s.db.Exec("DELETE FROM event_log")
	return err
}

func (s *Store) LogCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM event_log").Scan(&n)
	return n, err
}
