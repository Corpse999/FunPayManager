package funpay

import (
	"errors"
	"net/http"
	"testing"
)

func TestOfferSaveEmptyErrors(t *testing.T) {
	for _, body := range []string{`{"done":true,"errors":[]}`, `{"done":true,"errors":{}}`} {
		t.Run(body, func(t *testing.T) {
			site, client := authedSite(t)
			site.handle("/lots/offerSave", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
			form := &LotForm{LotID: 123, Fields: []FormField{{Name: "offer_id", Value: "123"}}}
			if err := client.SaveLot(ctxT(t), form); err != nil {
				t.Fatalf("save: %v", err)
			}
			if err := client.DeleteLot(ctxT(t), 123); err != nil {
				t.Fatalf("delete: %v", err)
			}
		})
	}
}

func TestOfferSaveRequiresConfirmation(t *testing.T) {
	for _, body := range []string{`{"done":false,"errors":[]}`, `{"errors":[]}`, `{}`, `null`, `{"done":null}`, `{"done":"true"}`, `{"done":1}`} {
		t.Run(body, func(t *testing.T) {
			site, client := authedSite(t)
			site.handle("/lots/offerSave", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
			err := client.SaveLot(ctxT(t), &LotForm{LotID: 123, Fields: []FormField{{Name: "offer_id", Value: "123"}}})
			if err == nil {
				t.Fatal("expected error for unconfirmed save")
			}
		})
	}
}

func TestOfferSaveNonEmptyErrors(t *testing.T) {
	for _, body := range []string{`{"done":true,"errors":[["price","bad"]]}`, `{"done":true,"errors":{"price":"bad"}}`, `{"done":true,"error":"bad","errors":[]}`, `{"errors":[null]}`, `{"errors":{"price":null}}`, `{"errors":true}`} {
		t.Run(body, func(t *testing.T) {
			site, client := authedSite(t)
			site.handle("/lots/offerSave", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
			err := client.SaveLot(ctxT(t), &LotForm{LotID: 123, Fields: []FormField{{Name: "offer_id", Value: "123"}}})
			var saveErr *LotSaveError
			if !errors.As(err, &saveErr) {
				t.Fatalf("expected LotSaveError, got %v", err)
			}
		})
	}
}
