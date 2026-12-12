package funpay

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

func sortStrings(s []string) { sort.Strings(s) }

// secret - строка, которая не выводится ни через fmt (%v, %+v, %#v, %s), ни через логи.
type secret string

func (secret) String() string                 { return "[redacted]" }
func (secret) GoString() string               { return "[redacted]" }
func (secret) Format(f fmt.State, verb rune)  { _, _ = f.Write([]byte("[redacted]")) }
func (s secret) reveal() string               { return string(s) }
func (s secret) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }
func (s secret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

// redactor вычищает известные секреты из произвольного текста.
type redactor struct {
	mu      sync.Mutex
	secrets []secret
}

func (r *redactor) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.secrets {
		if e.reveal() == s {
			return
		}
	}
	if len(s) >= 4 { // слишком короткие значения замазывать бессмысленно: сломают весь текст
		r.secrets = append(r.secrets, secret(s))
	}
}

func (r *redactor) clean(text string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.secrets {
		text = strings.ReplaceAll(text, s.reveal(), "***")
	}
	return text
}
