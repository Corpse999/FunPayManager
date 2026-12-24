package funpay

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func messageIDs(ev []Event) []int64 {
	var out []int64
	for _, m := range newMessages(ev) {
		out = append(out, m.ID)
	}
	return out
}

func sameIDs(got []int64, want ...int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// Покупатель оплатил и сразу написал: уведомление об оплате пришло между опросами и не должно потеряться.
func TestPollDeliversAllMessagesSincePreviousPoll(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.handle("/chat/history", historyFor(2003, histMsg{5099, 2003, "older"}, histMsg{5100, 2003, "old"},
		histMsg{5101, 0, "paid"}, histMsg{5102, 1001, "mine"}, histMsg{5103, 2003, "hi"}, histMsg{5104, 2003, "newer"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5103, "hi"))
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if ids := messageIDs(ev); !sameIDs(ids, 5101, 5102, 5103) {
		t.Fatalf("ids = %v, want 5101 5102 5103", ids)
	}
	ms := newMessages(ev)
	if !ms[0].System || ms[0].Text != "paid" || !ms[1].Mine || ms[2].Mine || ms[2].Text != "hi" {
		t.Fatalf("messages = %+v %+v %+v", ms[0], ms[1], ms[2])
	}
	// 5104 выдаёт следующий опрос, уже выданные не повторяются
	f.handle("/runner/", bookmarks("c", 2003, true, 5104, "newer"))
	ev, _ = c.Poll(ctxT(t))
	if ids := messageIDs(ev); !sameIDs(ids, 5104) {
		t.Fatalf("ids = %v, want 5104", ids)
	}
}

// Чата не было в списке. Новыми считаются сообщения новее всех, что были видны в прошлый опрос;
// давняя переписка из всплывшего чата за новую не выдаётся.
func TestPollNewChatDeliversOnlyFreshMessages(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2002, false, 5100, "other chat"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.handle("/chat/history", historyFor(2003, histMsg{4000, 2003, "last year"}, histMsg{5050, 0, "old order"},
		histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if ids := messageIDs(ev); !sameIDs(ids, 5101, 5102) {
		t.Fatalf("ids = %v, want 5101 5102", ids)
	}
}

// Сравнивать не с чем (в прошлый опрос список был пуст): выдаётся только последнее сообщение.
func TestPollWithoutReferenceDeliversOnlyLast(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 0, ""))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 2003, "a"}, histMsg{5102, 2003, "b"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "b"))
	ev, _ := c.Poll(ctxT(t))
	if ids := messageIDs(ev); !sameIDs(ids, 5102) {
		t.Fatalf("ids = %v, want 5102", ids)
	}
}

// После долгого перерыва (нода была без связи) пропущенное уже неактуально: выдаётся только последнее сообщение.
func TestPollAfterLongGapDeliversOnlyLast(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	c.poll.at = time.Now().Add(-maxMissedGap - time.Second)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	ev, _ := c.Poll(ctxT(t))
	if ids := messageIDs(ev); !sameIDs(ids, 5102) {
		t.Fatalf("ids = %v, want 5102", ids)
	}
}

// Поток сообщений в одном чате не должен вытеснить из очереди плагинов сообщения других покупателей.
func TestPollMissedMessagesBounded(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	var hist []histMsg
	for id := int64(5101); id <= 5200; id++ {
		hist = append(hist, histMsg{id, 2003, "spam"})
	}
	f.handle("/chat/history", historyFor(2003, hist...))
	f.handle("/runner/", bookmarks("b", 2003, true, 5200, "spam"))
	ev, _ := c.Poll(ctxT(t))
	ids := messageIDs(ev)
	if len(ids) != maxMissedPerChat+1 || ids[0] != 5200-maxMissedPerChat || ids[len(ids)-1] != 5200 {
		t.Fatalf("ids = %v", ids)
	}
}

type chatItem struct {
	id, msg int64
	unread  bool
	text    string
}

func chatList(tag string, items ...chatItem) http.HandlerFunc {
	var sb strings.Builder
	for _, it := range items {
		cls := ""
		if it.unread {
			cls = " unread"
		}
		sb.WriteString(`<a class="contact-item` + cls + `" data-id="` + itoa(it.id) + `" data-node-msg="` + itoa(it.msg) +
			`"><div class="media-user-name">Buyer</div><div class="contact-item-message">` + it.text + `</div></a>`)
	}
	h, _ := jsonString(sb.String())
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"` + tag + `","data":{"html":` + h + `}}]}`))
	}
}

// idle - ответ runner, когда список чатов не менялся.
func idle(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"same","data":false}]}`))
}

func historyDown(w http.ResponseWriter, _ *http.Request) { http.Error(w, "bad gateway", 502) }

func pollOK(t *testing.T, c *Client) []Event {
	t.Helper()
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func wantIDs(t *testing.T, ev []Event, want ...int64) {
	t.Helper()
	if ids := messageIDs(ev); !sameIDs(ids, want...) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

// Давний чат поднялся в список на место пропавшего: его последнее сообщение не новое.
func TestPollOldChatEnteringListIsNotNew(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", chatList("a", chatItem{2002, 5100, false, "x"}))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{4000, 0, "old paid"}))
	f.handle("/runner/", chatList("b", chatItem{2002, 5100, false, "x"}, chatItem{2003, 4000, false, "old paid"}))
	ev := pollOK(t, c)
	wantIDs(t, ev)
	if len(ev) != 1 || ev[0].Type != EventChatsChanged || ev[0].ChatID != 2003 {
		t.Fatalf("events = %+v", ev)
	}
}

// Чат, которого не было в первом списке после долгого перерыва, не приносит потом сообщения времён перерыва.
func TestPollLongGapForgetsChatsOutOfList(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", chatList("a", chatItem{2002, 5100, false, "x"}, chatItem{2003, 5050, false, "y"}))
	pollOK(t, c)
	c.poll.at = time.Now().Add(-8 * time.Hour)
	f.handle("/runner/", chatList("b", chatItem{2002, 5900, false, "x"}))
	f.handle("/chat/history", historyFor(2002, histMsg{5900, 2002, "x"}))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{5050, 2003, "y"}, histMsg{5200, 0, "paid during gap"}, histMsg{6000, 2003, "hi"}))
	f.handle("/runner/", chatList("c", chatItem{2003, 6000, true, "hi"}, chatItem{2002, 5900, false, "x"}))
	wantIDs(t, pollOK(t, c), 6000)
}

// Монотонные часы на Linux стоят, пока машина спит, поэтому перерыв считается по настенным.
func TestPollGapUsesWallClock(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", idle)
	pollOK(t, c)
	if s := c.poll.at.String(); strings.Contains(s, "m=") {
		t.Fatalf("monotonic reading kept: %s", s)
	}
}

// История не прочиталась: последнее сообщение выдаётся по превью сразу, пропущенные - когда история заработает.
func TestPollRetriesHistoryAfterFailure(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	ev := pollOK(t, c)
	wantIDs(t, ev, 5102)
	if ev[0].Pending {
		t.Fatal("incoming preview is delivered at once")
	}
	f.handle("/runner/", idle)
	f.handle("/chat/history", historyFor(2003, histMsg{5100, 2003, "old"}, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}))
	ev = pollOK(t, c)
	wantIDs(t, ev, 5101)
	if !ev[0].Missed || !ev[0].Message.System {
		t.Fatalf("event = %+v", ev[0])
	}
	wantIDs(t, pollOK(t, c))
}

// Пока история не читалась, пришло ещё одно сообщение: выдаётся всё, кроме уже выданного.
func TestPollRetryAfterMoreMessages(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	wantIDs(t, pollOK(t, c), 5102)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}, histMsg{5103, 1001, "mine"}, histMsg{5104, 2003, "ok"}))
	f.handle("/runner/", bookmarks("c", 2003, true, 5104, "ok"))
	wantIDs(t, pollOK(t, c), 5101, 5103, 5104)
}

// Превью, которому нельзя верить (автор неизвестен или похоже на уведомление о заказе), помечается Pending
// и потом приходит из истории ровно один раз.
func TestPollPendingPreviewComesFromHistory(t *testing.T) {
	const notice = "Покупатель Buyer оплатил заказ #ABCD1234."
	for name, it := range map[string]struct {
		chatItem
		author int64
	}{
		"order notice": {chatItem{2003, 5101, true, notice}, 0},
		"own message":  {chatItem{2003, 5101, false, "сто рублей"}, 1001},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := authedSite(t)
			f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
			pollOK(t, c)
			f.handle("/chat/history", historyDown)
			f.handle("/runner/", chatList("b", it.chatItem))
			ev := pollOK(t, c)
			wantIDs(t, ev, 5101)
			if !ev[0].Pending {
				t.Fatalf("event = %+v", ev[0])
			}
			f.handle("/runner/", idle)
			f.handle("/chat/history", historyFor(2003, histMsg{5101, it.author, it.text}))
			ev = pollOK(t, c)
			wantIDs(t, ev, 5101)
			if m := ev[0].Message; ev[0].Pending || !m.MineKnown || m.System != (it.author == 0) || m.Mine != (it.author == 1001) {
				t.Fatalf("message = %+v", m)
			}
			wantIDs(t, pollOK(t, c))
		})
	}
}

// Чатов с новыми сообщениями больше, чем запросов истории за опрос: остальные дочитываются следующими опросами.
func TestPollHistoryLimitLosesNothing(t *testing.T) {
	f, c := authedSite(t)
	const chats = maxHistoryLookups + 2
	var before, after []chatItem
	for i := int64(0); i < chats; i++ {
		before = append(before, chatItem{3000 + i, 5000 + i, false, "old"})
		after = append(after, chatItem{3000 + i, 6001 + 10*i, true, "hi"})
	}
	f.handle("/runner/", chatList("a", before...))
	pollOK(t, c)
	f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) {
		node, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64)
		i := node - 3000
		historyFor(node, histMsg{5000 + i, node, "old"}, histMsg{6000 + 10*i, 0, "paid"}, histMsg{6001 + 10*i, node, "hi"})(w, r)
	})
	f.handle("/runner/", chatList("b", after...))
	got := map[int64]int{}
	count := func(ev []Event) {
		for _, id := range messageIDs(ev) {
			got[id]++
		}
	}
	count(pollOK(t, c))
	if n := len(f.requests("/chat/history")); n != maxHistoryLookups {
		t.Fatalf("history lookups = %d", n)
	}
	f.handle("/runner/", idle)
	count(pollOK(t, c))
	count(pollOK(t, c))
	if len(got) != 2*chats {
		t.Fatalf("delivered %v", got)
	}
	for id, n := range got {
		if n != 1 {
			t.Errorf("message %d delivered %d times", id, n)
		}
	}
}

// Неработающую историю опрос перечитывает всё реже, а через maxMissedGap сдаётся.
func TestPollHistoryRetriesSlowDownAndStop(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	pollOK(t, c)
	f.handle("/runner/", idle)
	requests := func() int { return len(f.requests("/chat/history")) }
	const step = 5 * time.Second
	for d := step; d <= maxMissedGap; d += step {
		pass(c, step)
		wantIDs(t, pollOK(t, c))
	}
	if n := requests(); n < 20 || n > 30 { // опросов было 121
		t.Fatalf("history requests = %d", n)
	}
	n := requests()
	for range 12 {
		pass(c, step)
		wantIDs(t, pollOK(t, c))
	}
	if requests() > n || c.poll.chats[2003].owed != nil {
		t.Fatal("expired history must be given up")
	}
}

// Предел на чат не выбрасывает уведомления FunPay и собственные сообщения продавца.
func TestPollMissedLimitKeepsNoticesAndOwn(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	hist := []histMsg{{5101, 0, "paid"}, {5102, 1001, "mine"}}
	for id := int64(5103); id <= 5200; id++ {
		hist = append(hist, histMsg{id, 2003, "spam"})
	}
	f.handle("/chat/history", historyFor(2003, hist...))
	f.handle("/runner/", bookmarks("b", 2003, true, 5200, "spam"))
	ids := messageIDs(pollOK(t, c))
	if len(ids) != maxMissedPerChat+1 || ids[0] != 5101 || ids[1] != 5102 || ids[2] != 5200-maxMissedPerChat+2 {
		t.Fatalf("ids = %v", ids)
	}
}

// У последнего сообщения пустое превью: сообщения перед ним не теряются.
func TestPollEmptyPreviewStillReadsHistory(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, ""))
	if ev := pollOK(t, c); len(ev) != 1 || ev[0].Type != EventChatsChanged {
		t.Fatalf("events = %+v", ev)
	}
	f.handle("/runner/", idle)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, ""}))
	wantIDs(t, pollOK(t, c), 5101, 5102)
}

// Последнее сообщение удалили, список снова показывает предыдущее: оно уже было выдано.
func TestPollDeletedLastMessageIsNotRepeated(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 2003, "one"}, histMsg{5102, 2003, "two"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "two"))
	wantIDs(t, pollOK(t, c), 5101, 5102)
	f.handle("/runner/", bookmarks("c", 2003, true, 5101, "one"))
	ev := pollOK(t, c)
	wantIDs(t, ev)
	if len(ev) != 1 || ev[0].Type != EventChatsChanged {
		t.Fatalf("events = %+v", ev)
	}
}

// pass - прошло d: сдвигает в прошлое отметки времени опроса.
func pass(c *Client, d time.Duration) {
	c.poll.at = c.poll.at.Add(-d)
	for _, ch := range c.poll.chats {
		if ch.owed != nil {
			for i := range ch.owed.marks {
				ch.owed.marks[i].since = ch.owed.marks[i].since.Add(-d)
			}
			ch.owed.triedAt = ch.owed.triedAt.Add(-d)
			ch.owed.retryAt = ch.owed.retryAt.Add(-d)
		}
	}
}

// История не читалась несколько минут: пропущенное выдаётся вскоре после её восстановления, пока не прошло 10 минут.
func TestPollHistoryRecoversLate(t *testing.T) {
	for _, down := range []time.Duration{100 * time.Second, 330 * time.Second, 400 * time.Second, 500 * time.Second, 560 * time.Second} {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			f, c := authedSite(t)
			f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
			pollOK(t, c)
			f.handle("/chat/history", historyDown)
			f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
			wantIDs(t, pollOK(t, c), 5102)
			f.handle("/runner/", idle)
			const step = 5 * time.Second
			for at := step; at <= down+35*time.Second; at += step {
				pass(c, step)
				if at > down {
					f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}))
				}
				if ids := messageIDs(pollOK(t, c)); len(ids) > 0 {
					if !sameIDs(ids, 5101) || at <= down {
						t.Fatalf("at %v: ids = %v", at, ids)
					}
					return
				}
			}
			t.Fatalf("message lost, %d history requests", len(f.requests("/chat/history")))
		})
	}
}

// В чате висит старый долг (сообщение удалили до чтения истории). Новая оплата не получает остаток его срока.
func TestPollNewMessageDoesNotInheritOldDeadline(t *testing.T) {
	const notice = "Покупатель Buyer оплатил заказ #ABCD1234."
	for _, age := range []time.Duration{time.Minute, 310 * time.Second, 595 * time.Second, 599 * time.Second} {
		t.Run(age.String(), func(t *testing.T) {
			t.Parallel()
			f, c := authedSite(t)
			f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
			pollOK(t, c)
			f.handle("/chat/history", historyFor(2003, histMsg{5100, 2003, "old"}, histMsg{5101, 2003, "one"}))
			f.handle("/runner/", bookmarks("b", 2003, true, 5102, "deleted"))
			wantIDs(t, pollOK(t, c), 5101, 5102)
			f.handle("/runner/", idle)
			for left := age; left > 0; left -= 5 * time.Second { // опросы идут, просто нового нет
				pass(c, min(left, 5*time.Second))
				wantIDs(t, pollOK(t, c))
			}
			f.handle("/chat/history", historyDown)
			f.handle("/runner/", bookmarks("c", 2003, true, 5110, notice))
			if ev := pollOK(t, c); len(ev) != 1 || !ev[0].Pending {
				t.Fatalf("events = %+v", ev)
			}
			f.handle("/runner/", idle)
			f.handle("/chat/history", historyFor(2003, histMsg{5101, 2003, "one"}, histMsg{5110, 0, notice}))
			pass(c, 5*time.Second)
			wantIDs(t, pollOK(t, c), 5110)
		})
	}
}

// Чаты, история которых не читается, не занимают все запросы: чат с новым сообщением читается сразу.
func TestPollFailingChatsDoNotDelayOthers(t *testing.T) {
	f, c := authedSite(t)
	var before, after []chatItem
	for i := int64(0); i <= maxHistoryLookups; i++ {
		before = append(before, chatItem{3000 + i, 5000 + i, false, "old"})
		after = append(after, chatItem{3000 + i, 6000 + 10*i, true, "hi"})
	}
	const healthy = 3000 + maxHistoryLookups
	f.handle("/runner/", chatList("a", before...))
	pollOK(t, c)
	f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("node") != itoa(healthy) {
			historyDown(w, r)
			return
		}
		historyFor(healthy, histMsg{6049, 0, "paid"}, histMsg{6050, healthy, "hi"})(w, r)
	})
	f.handle("/runner/", chatList("b", append(after[:maxHistoryLookups:maxHistoryLookups], before[maxHistoryLookups])...))
	pollOK(t, c)
	pass(c, 5*time.Second)
	f.handle("/runner/", chatList("c", after...))
	wantIDs(t, pollOK(t, c), 6049, 6050)
}

// Чат раньше приходил без ID, теперь сайт его показал. Сообщение старое: ID меньше уже виденных.
func TestPollOldIDInKnownChatIsNotNew(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", chatList("a", chatItem{2002, 5100, false, "x"}, chatItem{2003, 0, false, "old"}))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{4000, 2003, "old"}))
	f.handle("/runner/", chatList("b", chatItem{2002, 5100, false, "x"}, chatItem{2003, 4000, false, "old"}))
	wantIDs(t, pollOK(t, c))
}

// Последнее сообщение выдано по превью и потом удалено: предупреждать о потере не о чем.
func TestPollNoFalseLossWarning(t *testing.T) {
	for name, lost := range map[string]bool{"deleted after preview": false, "history down": true} {
		t.Run(name, func(t *testing.T) {
			f, c := authedSite(t)
			var logs []string
			c.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
			f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
			pollOK(t, c)
			f.handle("/chat/history", historyFor(2003, histMsg{5101, 2003, "one"}))
			if lost {
				f.handle("/chat/history", historyDown)
			}
			f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
			pollOK(t, c)
			f.handle("/runner/", idle)
			for i := 0; i < 125; i++ {
				pass(c, 5*time.Second)
				wantIDs(t, pollOK(t, c))
			}
			if c.poll.chats[2003].owed != nil {
				t.Fatal("history is still awaited")
			}
			if got := strings.Contains(strings.Join(logs, "\n"), "gave up"); got != lost {
				t.Fatalf("warning = %v, want %v: %q", got, lost, logs)
			}
		})
	}
}

// То же, но перед самым сроком пришло новое сообщение, а история в этот момент не читается.
func TestPollNoFalseLossWarningAfterNewMessage(t *testing.T) {
	f, c := authedSite(t)
	var logs []string
	c.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 2003, "one"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	wantIDs(t, pollOK(t, c), 5101, 5102)
	pass(c, 590*time.Second)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("c", 2003, true, 5110, "new"))
	wantIDs(t, pollOK(t, c), 5110)
	pass(c, 15*time.Second)
	f.handle("/runner/", idle)
	pollOK(t, c)
	if s := strings.Join(logs, "\n"); strings.Contains(s, "gave up") {
		t.Fatal(s)
	}
}

// При обрезке остаются все собственные сообщения: среди них может быть и ручной ответ продавца, и автоответ.
func TestLimitMissedKeepsAllOwn(t *testing.T) {
	var msgs []Message
	for id := int64(1); id <= 40; id++ {
		msgs = append(msgs, Message{ID: id, Mine: id == 2 || id == 10, System: id == 1})
	}
	got := limitMissed(msgs)
	if len(got) != maxMissedPerChat || got[0].ID != 1 || got[1].ID != 2 || got[2].ID != 10 || got[3].ID != 40-maxMissedPerChat+4 {
		t.Fatalf("%+v", got)
	}
}

// Одно чтение истории не удалось, а остальные чаты пишут в каждом опросе: повтор всё равно получает свою очередь.
func TestPollBusyChatsDoNotStarveRetry(t *testing.T) {
	const notice = "Покупатель Buyer оплатил заказ #ABCD1234."
	f, c := authedSite(t)
	list := func(round, paid int64) []chatItem {
		items := []chatItem{{3000, paid, true, notice}}
		for i := int64(1); i <= maxHistoryLookups; i++ {
			items = append(items, chatItem{3000 + i, 6000 + 10*round + i, true, "hi"})
		}
		return items
	}
	f.handle("/runner/", chatList("a", list(0, 5100)...))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", chatList("b", list(0, 5110)...))
	pollOK(t, c)
	for round := int64(1); round <= 4; round++ {
		pass(c, 5*time.Second)
		f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) {
			node, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64)
			if node == 3000 {
				historyFor(node, histMsg{5110, 0, notice})(w, r)
				return
			}
			historyFor(node, histMsg{6000 + 10*round + node - 3000, node, "hi"})(w, r)
		})
		f.handle("/runner/", chatList("r"+itoa(round), list(round, 5110)...))
		if slices.Contains(messageIDs(pollOK(t, c)), 5110) {
			return
		}
	}
	t.Fatal("payment notice is not delivered")
}

// Сайт после перерыва сначала отдал пустой список: известные чаты не забываются, и старое не выдаётся ещё раз.
func TestPollEmptyListAfterGapKeepsState(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}))
	f.handle("/runner/", bookmarks("b", 2003, true, 5101, "paid"))
	wantIDs(t, pollOK(t, c), 5101)
	pass(c, 11*time.Minute)
	f.handle("/runner/", chatList("empty"))
	wantIDs(t, pollOK(t, c))
	f.handle("/runner/", bookmarks("c", 2003, true, 5101, "paid"))
	wantIDs(t, pollOK(t, c))

	// перерыв не забыт: после пустого списка из пропущенного выдаётся только последнее
	pass(c, 11*time.Minute)
	f.handle("/runner/", chatList("empty"))
	pollOK(t, c)
	f.handle("/chat/history", historyFor(2003, histMsg{5102, 2003, "stale"}, histMsg{5103, 2003, "hi"}))
	f.handle("/runner/", bookmarks("d", 2003, true, 5103, "hi"))
	wantIDs(t, pollOK(t, c), 5103)
}

// Пауза до повтора считается от конца неудачного чтения: зависшая история не перечитывается в каждом опросе.
func TestPollRetryPauseStartsAfterRead(t *testing.T) {
	const hang = 200 * time.Millisecond
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	pollOK(t, c)
	f.handle("/runner/", idle)
	f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(hang)
		historyDown(w, r)
	})
	start := time.Now()
	pollOK(t, c)
	if got := c.poll.chats[2003].owed.retryAt.Sub(start); got < hang+retryPause(2) {
		t.Fatalf("next try in %v", got)
	}
}

// Часы перевели назад: ждать, пока они догонят прежнее время, не нужно.
func TestPollClockMovedBack(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	pollOK(t, c)
	f.handle("/chat/history", historyDown)
	f.handle("/runner/", bookmarks("b", 2003, true, 5102, "hi"))
	wantIDs(t, pollOK(t, c), 5102)
	pass(c, -time.Hour)
	f.handle("/runner/", idle)
	f.handle("/chat/history", historyFor(2003, histMsg{5101, 0, "paid"}, histMsg{5102, 2003, "hi"}))
	wantIDs(t, pollOK(t, c), 5101)
}

// Чат раньше приходил без ID. Новым сообщение считается, только если изменился и текст.
func TestPollIDAppearsInKnownChat(t *testing.T) {
	for text, want := range map[string][]int64{"old": nil, "fresh": {5105}} {
		f, c := authedSite(t)
		f.handle("/runner/", chatList("a", chatItem{2003, 0, false, "old"}, chatItem{2002, 5100, false, "x"}))
		pollOK(t, c)
		f.handle("/chat/history", historyFor(2003, histMsg{5105, 2003, text}))
		f.handle("/runner/", chatList("b", chatItem{2003, 5105, false, text}, chatItem{2002, 5100, false, "x"}))
		wantIDs(t, pollOK(t, c), want...)
	}
}

// Случайные сбои списка и истории: каждое сообщение доходит ровно один раз.
func TestPollRandomFailuresDeliverExactlyOnce(t *testing.T) {
	const notice = "Покупатель Buyer оплатил заказ #ABCD1234."
	for seed := uint64(1); seed <= 40; seed++ {
		rnd := rand.New(rand.NewPCG(seed, 1))
		f, c := authedSite(t)
		chats := 1 + rnd.IntN(12)
		hist := make([][]histMsg, chats)
		next := int64(5000)
		add := func(i int) {
			next++
			m := histMsg{next, 3000 + int64(i), "hi"}
			switch rnd.IntN(4) {
			case 0:
				m.author, m.text = 0, notice
			case 1:
				m.author, m.text = 1001, "mine"
			}
			hist[i] = append(hist[i], m)
		}
		for i := range hist {
			add(i)
		}
		first := next
		got := map[int64]int{}
		version := 0
		poll := func(ok bool) {
			var items []chatItem
			byNode := map[string]http.HandlerFunc{}
			for i, msgs := range hist {
				m, id := msgs[len(msgs)-1], 3000+int64(i)
				items = append(items, chatItem{id, m.id, m.author != 1001, m.text})
				byNode[itoa(id)] = historyFor(id, msgs...)
				if !ok && rnd.IntN(3) == 0 {
					byNode[itoa(id)] = historyDown
				}
			}
			version++
			f.handle("/runner/", chatList("t"+strconv.Itoa(version), items...))
			if !ok && rnd.IntN(4) == 0 {
				f.handle("/runner/", historyDown)
			}
			f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) { byNode[r.URL.Query().Get("node")](w, r) })
			pass(c, 5*time.Second)
			ev, _ := c.Poll(ctxT(t))
			for _, e := range ev {
				if e.Type == EventNewMessage && !e.Pending && e.Message.MineKnown {
					got[e.Message.ID]++
				}
			}
		}
		poll(true)
		for range 25 {
			for i := range hist {
				if rnd.IntN(4) == 0 {
					for range 1 + rnd.IntN(3) {
						add(i)
					}
				}
			}
			poll(false)
		}
		for range 20 { // сайт работает: дочитывается всё, что осталось
			poll(true)
		}
		for id := first + 1; id <= next; id++ {
			if got[id] != 1 {
				t.Fatalf("seed %d: message %d delivered %d times", seed, id, got[id])
			}
		}
		if len(got) != int(next-first) {
			t.Fatalf("seed %d: old messages delivered: %v", seed, got)
		}
	}
}
