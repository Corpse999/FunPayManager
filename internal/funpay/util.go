package funpay

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// flexInt - число, которое сайт может прислать как число, строку, false или null.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	s := strings.Trim(string(b), `"`)
	switch s {
	case "", "null", "false":
		*f = 0
		return nil
	case "true":
		*f = 1
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		fl, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return err
		}
		n = int64(fl)
	}
	*f = flexInt(n)
	return nil
}

// truthy: error в ответах FunPay приходит как 0/1, true/false или строка с текстом.
func truthy(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	switch s {
	case "", "null", "false", "0", `""`, `"0"`:
		return false
	}
	return true
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, " ", " "))
}

func atoiLoose(s string) int {
	s = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	n, _ := strconv.Atoi(s)
	return n
}

// selText возвращает текст элемента с <br> как переводами строк.
func selText(s *goquery.Selection) string {
	if s.Length() == 0 {
		return ""
	}
	c := s.Clone()
	c.Find("br").ReplaceWithHtml("\n")
	return strings.TrimSpace(c.Text())
}

const tagAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// randomTag - 8-символьный тег для объектов runner: пока тег не совпадает с серверным, сайт отдаёт данные целиком.
func randomTag() string {
	b := make([]byte, 8)
	for i := range b {
		b[i] = tagAlphabet[rand.IntN(len(tagAlphabet))]
	}
	return string(b)
}
