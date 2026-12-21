package plugins

import (
	"sync"
	"time"
)

// rate — параметры token bucket: запас и скорость пополнения.
type rate struct{ burst, perSec float64 }

// Лимиты запросов плагина к аккаунтам. Действуют в родителе и не сбрасываются перезапуском процесса плагина.
var (
	writePerAccount = rate{burst: 20, perSec: 0.5} // chats.send и orders.replyReview
	writePerPlugin  = rate{burst: 120, perSec: 5}
	readPerAccount  = rate{burst: 30, perSec: 1} // chats.list, lots.list, orders.review
	readPerPlugin   = rate{burst: 300, perSec: 10}
)

const (
	// limiterPruneAt — с какого числа корзин при добавлении новой удаляются полные (давно не используемые).
	limiterPruneAt = 256
	// limitWarnEvery — как часто писать в журнал о превышении частоты одним плагином.
	limitWarnEvery = time.Minute
)

type bucket struct {
	rate
	tokens float64
	last   time.Time
}

func (b *bucket) refill(now time.Time) {
	b.tokens = min(b.burst, b.tokens+max(0, now.Sub(b.last).Seconds())*b.perSec)
	b.last = now
}

type bucketKey struct {
	plugin, account string // account == "" — общий лимит плагина
	write           bool
}

// hostLimiter ограничивает частоту действий плагинов от имени аккаунтов.
type hostLimiter struct {
	mu      sync.Mutex
	buckets map[bucketKey]*bucket
	warned  map[string]time.Time
}

func newHostLimiter() *hostLimiter {
	return &hostLimiter{buckets: map[bucketKey]*bucket{}, warned: map[string]time.Time{}}
}

// allow списывает один запрос. warn — о превышении пора написать в журнал.
// Исчерпанный лимит известного аккаунта общий запас не расходует: иначе отказы по одному аккаунту блокировали бы
// остальные. Для нового аккаунта общий лимит проверяется первым: accountID присылает недоверенный плагин, и выдуманные ID
// не должны плодить корзины быстрее, чем позволяет общий лимит.
func (l *hostLimiter) allow(pluginID, accountID string, write bool, now time.Time) (ok, warn bool) {
	perPlugin, perAccount := readPerPlugin, readPerAccount
	if write {
		perPlugin, perAccount = writePerPlugin, writePerAccount
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	acc := bucketKey{plugin: pluginID, account: accountID, write: write}
	if !l.empty(acc, now) && l.take(bucketKey{plugin: pluginID, write: write}, perPlugin, now) && l.take(acc, perAccount, now) {
		return true, false
	}
	if last, seen := l.warned[pluginID]; !seen || now.Sub(last) >= limitWarnEvery {
		l.warned[pluginID] = now
		warn = true
	}
	return false, warn
}

// empty — корзина уже есть и в ней нет ни одного запроса.
func (l *hostLimiter) empty(k bucketKey, now time.Time) bool {
	b := l.buckets[k]
	if b == nil {
		return false
	}
	b.refill(now)
	return b.tokens < 1
}

func (l *hostLimiter) take(k bucketKey, r rate, now time.Time) bool {
	b := l.buckets[k]
	if b == nil {
		if len(l.buckets) >= limiterPruneAt {
			for key, old := range l.buckets {
				if old.refill(now); old.tokens >= old.burst {
					delete(l.buckets, key)
				}
			}
		}
		b = &bucket{rate: r, tokens: r.burst, last: now}
		l.buckets[k] = b
	}
	b.refill(now)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
