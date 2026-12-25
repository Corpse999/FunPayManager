package main

import (
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"testing"

	"funpay-manager/internal/panel"
)

func TestToastXML(t *testing.T) {
	for sound, want := range map[string][2]string{"Notification.IM": {"ms-winsoundevent:Notification.IM", ""}, "": {"", "true"}} {
		s, err := toastXML(panel.Notification{ID: "abc", Title: `Сообщение от <b> & "x"`, Body: "Привет <i>", Sound: sound})
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Launch string   `xml:"launch,attr"`
			Texts  []string `xml:"visual>binding>text"`
			Audio  struct {
				Src    string `xml:"src,attr"`
				Silent string `xml:"silent,attr"`
			} `xml:"audio"`
		}
		if err := xml.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
		if len(v.Texts) != 2 || v.Texts[0] != `Сообщение от <b> & "x"` || v.Texts[1] != "Привет <i>" || v.Audio.Src != want[0] || v.Audio.Silent != want[1] {
			t.Errorf("%q: %+v", sound, v)
		}
		// так Wails разбирает щелчок
		raw, err := base64.StdEncoding.DecodeString(v.Launch)
		var click struct {
			Action  string `json:"action"`
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		}
		if err != nil || json.Unmarshal(raw, &click) != nil || click.Action == "" || click.Payload.ID != "abc" {
			t.Errorf("щелчок: %s", raw)
		}
	}
}
