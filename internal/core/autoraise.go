package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"time"

	"funpay-manager/internal/funpay"
)

// Автоподнятие лотов. Перерыв между поднятиями у FunPay общий на всю игру, поэтому её разделы поднимаются одним запросом,
// а срок следующей попытки берётся из ответа сайта. Состояние хранится в базе: перезапуск ноды не вызывает лишних попыток.

const (
	raiseKV = "sys:raise" // ключ - id аккаунта, значение - raiseState

	raiseListEvery = 30 * time.Minute // как часто перечитывать список лотов
	raiseRefused   = 30 * time.Minute // повтор после отказа, в котором нет срока
	raiseConfirm   = 2 * time.Hour    // повтор, если сайт просит подтверждение в браузере
	raiseMinWait   = time.Minute
	raisePauseBase = 5 * time.Minute
	raisePauseMax  = 2 * time.Hour
)

type raiseGame struct {
	Name   string  `json:"name"` // названия разделов
	Nodes  []int64 `json:"nodes"`
	From   int64   `json:"from"`   // unix ms, когда записан Next
	Next   int64   `json:"next"`   // unix ms: раньше не пробовать
	Raised int64   `json:"raised"` // unix ms последнего поднятия
	Error  string  `json:"error"`
}

// pending: срок игры ещё не наступил. Срок, записанный «в будущем», недействителен: часы сервера переводили назад.
func (g raiseGame) pending() bool {
	now := time.Now().UnixMilli()
	return g.Next > now && g.From <= now+time.Minute.Milliseconds()
}

// wait откладывает игру до next (unix ms).
func (g raiseGame) wait(next int64) raiseGame {
	g.From, g.Next = time.Now().UnixMilli(), next
	return g
}

type raiseState struct {
	Enabled   bool                `json:"enabled"`
	User      int64               `json:"user"`  // чей это список: ключ аккаунта могли заменить
	Nodes     map[int64]int64     `json:"nodes"` // раздел -> игра
	Games     map[int64]raiseGame `json:"games"`
	CheckedAt int64               `json:"checked_at"` // unix ms чтения списка лотов: от него считается срок следующего
	Pause     int64               `json:"pause"`      // unix ms: до этого времени никаких запросов
	Fails     int                 `json:"fails"`      // сбоев подряд
	Error     string              `json:"error"`
}

func (s *session) readRaise(id string) (raiseState, error) {
	var st raiseState
	raw, ok, err := s.st.KVGet(raiseKV, id)
	if err != nil || !ok {
		return st, err
	}
	if json.Unmarshal([]byte(raw), &st) != nil {
		return raiseState{}, nil // запись испорчена: автоподнятие выключено, пока его не включат снова
	}
	return st, nil
}

func (s *session) loadRaise(id string) raiseState {
	st, _ := s.readRaise(id)
	return st
}

// updateRaise меняет сохранённое состояние. Поднятие и тумблер пишут его одновременно, поэтому каждый меняет только своё.
func (s *session) updateRaise(id string, f func(st *raiseState)) error {
	s.raiseMu.Lock()
	defer s.raiseMu.Unlock()
	st, err := s.readRaise(id)
	if err != nil {
		return err
	}
	f(&st)
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.st.KVSet(raiseKV, id, string(b))
}

func (st raiseState) dto() AutoRaiseDTO {
	d := AutoRaiseDTO{Supported: true, Enabled: st.Enabled, CheckedAt: st.CheckedAt, Games: len(st.Games), Error: st.Error}
	next := int64(math.MaxInt64)
	for _, id := range st.order() {
		g := st.Games[id]
		next, d.RaisedAt = min(next, g.Next), max(d.RaisedAt, g.Raised)
		if d.Error == "" && g.Error != "" {
			d.Error = g.Name + ": " + g.Error
		}
	}
	if len(st.Games) == 0 {
		next = 0
		if st.CheckedAt > 0 {
			next = st.CheckedAt + raiseListEvery.Milliseconds()
		}
	}
	if st.Enabled {
		d.NextAt = max(next, st.Pause)
	}
	return d
}

// order - игры, начиная с той, что ждёт дольше.
func (st raiseState) order() []int64 {
	ids := make([]int64, 0, len(st.Games))
	for id := range st.Games {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int {
		return cmp.Or(cmp.Compare(st.Games[a].Next, st.Games[b].Next), cmp.Compare(a, b))
	})
	return ids
}

// AutoRaise - включено ли автоподнятие аккаунта и как оно идёт.
func (c *Core) AutoRaise(accountID string) (AutoRaiseDTO, error) {
	s, err := c.need()
	if err != nil {
		return AutoRaiseDTO{}, err
	}
	if _, err := s.accs.Get(accountID); err != nil {
		return AutoRaiseDTO{}, c.wrap(err)
	}
	st, err := s.readRaise(accountID)
	return st.dto(), c.wrap(err)
}

// SetAutoRaise включает или выключает автоподнятие. Сроки сохраняются: частое переключение не вызывает лишних попыток.
func (c *Core) SetAutoRaise(accountID string, on bool) (AutoRaiseDTO, error) {
	s, err := c.need()
	if err != nil {
		return AutoRaiseDTO{}, err
	}
	s.lcMu.Lock() // аккаунт не должен исчезнуть между проверкой и записью
	defer s.lcMu.Unlock()
	if _, err := s.accs.Get(accountID); err != nil {
		return AutoRaiseDTO{}, c.wrap(err)
	}
	var st raiseState
	changed := false
	if err := s.updateRaise(accountID, func(x *raiseState) {
		changed, x.Enabled = x.Enabled != on, on
		st = *x
	}); err != nil {
		return AutoRaiseDTO{}, c.wrap(err)
	}
	if changed {
		c.logf(s, accountID, "info", "core", "автоподнятие лотов "+map[bool]string{true: "включено", false: "выключено"}[on])
	}
	return st.dto(), nil
}

// raiseLoop работает рядом с опросом аккаунта и останавливается вместе с ним.
func (w *worker) raiseLoop(ctx context.Context, cl *funpay.Client) {
	for sleepCtx(ctx, w.c.cfg.RaiseCheck) {
		if w.getStatus().State == StateOnline {
			w.raiseDue(ctx, cl)
		}
	}
}

// raisePending: время at ещё не наступило. Слишком далёкое время недействительно: часы переводили назад.
func raisePending(at int64, limit time.Duration) bool {
	left := at - time.Now().UnixMilli()
	return left > 0 && left <= limit.Milliseconds()
}

func inMs(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }

// raiseDue поднимает игры, у которых подошёл срок.
func (w *worker) raiseDue(ctx context.Context, cl *funpay.Client) {
	st, err := w.s.readRaise(w.acc.ID)
	user := cl.UserID()
	if err != nil || !st.Enabled || user == 0 {
		return
	}
	if st.User != user {
		if !w.saveRaise(func(x *raiseState) { *x = raiseState{Enabled: x.Enabled, User: user}; st = *x }) {
			return
		}
	}
	if raisePending(st.Pause, raisePauseMax) {
		return
	}
	if !raisePending(st.CheckedAt+raiseListEvery.Milliseconds(), raiseListEvery) {
		games, nodes, err := w.raiseGames(ctx, cl, st.Nodes)
		if ctx.Err() != nil || errors.Is(err, errRaiseOff) {
			return
		}
		note := ""
		if errors.Is(err, errRaiseUnread) {
			note, err = err.Error(), nil
		}
		if !w.saveRaise(func(x *raiseState) {
			x.Nodes = nodes // найденное до сбоя пригодится в следующий раз
			if err == nil {
				for id, g := range games {
					if old, ok := x.Games[id]; ok {
						g.From, g.Next, g.Raised, g.Error = old.From, old.Next, old.Raised, old.Error
						games[id] = g
					}
				}
				x.Games, x.Error, x.CheckedAt = games, note, time.Now().UnixMilli()
			}
			st = *x
		}) {
			return
		}
		if err != nil {
			w.raiseHalt(err, 0)
			return
		}
	}
	for _, id := range st.order() {
		if st.Games[id].pending() {
			continue
		}
		if w.getStatus().State != StateOnline || !w.raiseOne(ctx, cl, id) || !sleepCtx(ctx, jitter(w.c.cfg.RaisePause)) {
			return
		}
	}
}

// raiseOne поднимает лоты одной игры; false - проход надо прекратить.
func (w *worker) raiseOne(ctx context.Context, cl *funpay.Client, id int64) bool {
	var g raiseGame
	ok := false
	// Срок сдвигается до запроса: если ответ не удастся сохранить, запросы не пойдут один за другим.
	if !w.saveRaise(func(x *raiseState) {
		if g, ok = x.Games[id]; !ok || !x.Enabled {
			ok = false
			return
		}
		x.Games[id] = g.wait(inMs(raisePauseBase))
	}) || !ok {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, opTimeout)
	res, err := cl.RaiseLots(cctx, id, g.Nodes)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	o := raisePlan(res, err)
	if o.halt {
		w.raiseHalt(err, id)
		return false
	}
	o.note = truncate(redact(o.note, w.secrets()), 200)
	switch {
	case o.raised:
		w.c.logf(w.s, w.acc.ID, "info", "core", "подняты лоты: "+g.Name)
	case o.note != "" && o.note != g.Error: // тот же отказ каждые полчаса журнал не засоряет
		w.c.logf(w.s, w.acc.ID, "warn", "core", "лоты не подняты: "+g.Name+": "+o.note)
	}
	return w.saveRaise(func(x *raiseState) {
		x.Fails, x.Pause, x.Error = 0, 0, ""
		cur, ok := x.Games[id]
		if !ok {
			return
		}
		cur = cur.wait(inMs(o.after))
		cur.Error = o.note
		if o.raised {
			cur.Raised = time.Now().UnixMilli()
		}
		x.Games[id] = cur
	})
}

// raiseHalt откладывает все запросы: сайт недоступен или ограничил их. С каждым сбоем подряд пауза растёт.
// Игра, на которой это случилось (0 - не на игре), становится последней в очереди, чтобы не заслонять остальные.
func (w *worker) raiseHalt(err error, game int64) {
	msg := w.c.humanError(err, w.secrets()...)
	first := false
	w.saveRaise(func(x *raiseState) {
		x.Fails++
		first = x.Fails == 1
		x.Pause, x.Error = inMs(backoff(x.Fails, raisePauseBase, raisePauseMax)), msg
		if g, ok := x.Games[game]; ok {
			x.Games[game] = g.wait(x.Pause)
		} else if len(x.Games) > 0 { // не прочитан список: после паузы сначала поднимаются известные игры
			x.CheckedAt = x.Pause
		}
	})
	if first {
		w.c.logf(w.s, w.acc.ID, "warn", "core", "автоподнятие лотов приостановлено: "+msg)
	}
}

func (w *worker) saveRaise(f func(x *raiseState)) bool {
	err := w.s.updateRaise(w.acc.ID, f)
	if err != nil {
		w.clientLog("не удалось сохранить состояние автоподнятия: %s", w.c.humanError(err))
	}
	return err == nil
}

var (
	errRaiseOff    = errors.New("автоподнятие выключено")
	errRaiseUnread = errors.New("Не удалось определить игру ни у одного раздела с активными лотами")
)

// raiseGames читает лоты аккаунта и собирает разделы с активными лотами по играм. known - уже известные игры разделов.
// Второй результат - игры разделов, в том числе при ошибке: те, что успели узнать.
func (w *worker) raiseGames(ctx context.Context, cl *funpay.Client, known map[int64]int64) (map[int64]raiseGame, map[int64]int64, error) {
	cctx, cancel := context.WithTimeout(ctx, opTimeout)
	lots, err := cl.MyLots(cctx)
	cancel()
	if err != nil {
		return nil, known, err
	}
	games, nodes := map[int64]raiseGame{}, map[int64]int64{}
	fail := func(err error) (map[int64]raiseGame, map[int64]int64, error) {
		for n, g := range known {
			nodes[n] = g
		}
		return nil, nodes, err
	}
	seen := map[int64]bool{}
	for _, l := range lots {
		if l.IsChips || !l.Active || l.NodeID <= 0 || seen[l.NodeID] {
			continue
		}
		seen[l.NodeID] = true
		game := known[l.NodeID]
		if game == 0 {
			if !w.s.loadRaise(w.acc.ID).Enabled {
				return fail(errRaiseOff)
			}
			if !sleepCtx(ctx, w.c.cfg.RaisePause/5) {
				return fail(ctx.Err())
			}
			cctx, cancel := context.WithTimeout(ctx, opTimeout)
			game, err = cl.GameIDForNode(cctx, l.NodeID)
			cancel()
			// 403 здесь - закрытый раздел: список лотов только что прочитан с тем же ключом
			if err != nil && siteDown(err) && !errors.Is(err, funpay.ErrUnauthorized) {
				return fail(err)
			}
			if err != nil || game <= 0 { // один непонятный раздел не мешает остальным
				if !w.raiseSkipped[l.NodeID] {
					w.raiseSkipped[l.NodeID] = true
					w.c.logf(w.s, w.acc.ID, "warn", "core", "раздел «"+l.Category+"» ("+strconv.FormatInt(l.NodeID, 10)+") не поднимается: не удалось определить игру")
				}
				continue
			}
		}
		nodes[l.NodeID] = game
		g := games[game]
		g.Nodes = append(g.Nodes, l.NodeID)
		g.Name = truncate(strings.TrimPrefix(g.Name+", "+cmp.Or(l.Category, strconv.FormatInt(l.NodeID, 10)), ", "), 100)
		games[game] = g
	}
	if len(games) == 0 && len(seen) > 0 {
		return games, nodes, errRaiseUnread
	}
	return games, nodes, nil
}

// siteDown: ошибка относится не к одному разделу или игре, а к связи с сайтом или к аккаунту. Страница с ошибкой
// бывает и у одного раздела, поэтому она не считается; если лежит весь сайт, об этом скажет опрос аккаунта.
func siteDown(err error) bool {
	var (
		pe *funpay.ParseError
		he *funpay.HTTPError
	)
	return !errors.As(err, &pe) && !errors.As(err, &he)
}

// raiseOutcome - что делать после ответа сайта.
type raiseOutcome struct {
	after  time.Duration // когда пробовать эту игру снова
	raised bool
	halt   bool   // сайт недоступен или ограничил запросы: остановить всё
	note   string // отказ, о котором стоит сказать пользователю
}

func raisePlan(res funpay.Raised, err error) raiseOutcome {
	// Случайная добавка: поднятия разных аккаунтов и игр не должны приходить секунда в секунду.
	spread := time.Second + time.Duration(rand.Int63n(int64(90*time.Second)))
	wait := func(sec int) time.Duration { return max(time.Duration(sec)*time.Second, raiseMinWait) + spread }
	var (
		re *funpay.RaiseError
		he *funpay.HTTPError
	)
	switch {
	case err == nil && res.Wait > 0:
		return raiseOutcome{after: wait(res.Wait), raised: true}
	case err == nil:
		// Срок неизвестен. Ранняя попытка безвредна: сайт откажет и назовёт точный срок.
		return raiseOutcome{after: raisePauseBase + time.Duration(rand.Int63n(int64(raisePauseBase))), raised: true}
	case errors.As(err, &re) && re.Confirm:
		return raiseOutcome{after: max(wait(re.Wait), raiseConfirm+spread), note: re.Message}
	case errors.As(err, &re) && re.Wait > 0:
		return raiseOutcome{after: wait(re.Wait)}
	case errors.As(err, &re):
		return raiseOutcome{after: raiseRefused + spread, note: cmp.Or(re.Message, "FunPay отказал без объяснения")}
	case errors.As(err, &he):
		return raiseOutcome{after: raiseRefused + spread, note: "FunPay ответил ошибкой HTTP " + itoa(he.Status)}
	case siteDown(err):
		return raiseOutcome{halt: true}
	}
	return raiseOutcome{after: raiseRefused + spread, note: "Непонятный ответ FunPay (возможно, сайт изменился)"}
}
