package funpay

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func encodePNG(t *testing.T, w, h int) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// encodeAPNG - PNG с блоком acTL (признак анимации) сразу после IHDR.
func encodeAPNG(t *testing.T) []byte {
	b := encodePNG(t, 4, 3)
	const ihdrEnd = 8 + 8 + 13 + 4 // подпись, заголовок блока, IHDR, CRC
	body := append([]byte("acTL"), 0, 0, 0, 2, 0, 0, 0, 0)
	chunk := binary.BigEndian.AppendUint32(nil, 8)
	chunk = append(chunk, body...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(body))
	return slices.Concat(b[:ihdrEnd], chunk, b[ihdrEnd:])
}

func TestFetchImage(t *testing.T) {
	small, bomb := encodePNG(t, 4, 3), encodePNG(t, 8000, 6000) // bomb: 48 Мп при маленьком файле
	var gotCookie string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		switch r.URL.Path {
		case "/img.png":
			_, _ = w.Write(small)
		case "/bomb.png":
			_, _ = w.Write(bomb)
		case "/anim.png":
			_, _ = w.Write(encodeAPNG(t))
		case "/anim.gif":
			_ = gif.Encode(w, image.NewPaletted(image.Rect(0, 0, 4, 3), color.Palette{color.Black}), nil)
		case "/fake.png":
			_, _ = w.Write(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...))
		case "/page.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		case "/redir":
			http.Redirect(w, r, "/img.png", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := New(Config{GoldenKey: "secretkey123", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	d, err := c.FetchImage(ctx, srv.URL+"/img.png")
	if err != nil || !strings.HasPrefix(d, "data:image/png;base64,") {
		t.Fatalf("png: %q %v", d, err)
	}
	if gotCookie != "" {
		t.Errorf("cookie sent with image request: %q", gotCookie)
	}
	for _, p := range []string{"/page.svg", "/bomb.png", "/fake.png", "/anim.gif", "/anim.png"} {
		if _, err := c.FetchImage(ctx, srv.URL+p); !errors.Is(err, ErrBadImage) {
			t.Errorf("%s: want ErrBadImage, got %v", p, err)
		}
	}
	if _, err := c.FetchImage(ctx, srv.URL+"/redir"); err == nil {
		t.Error("redirect followed")
	}
	for _, bad := range []string{
		"https://evil.example/x.png",
		"https://funpay.com.evil.example/x.png",
		"http://sfunpay.com/x.png",
		"https://sfunpay.com:8443/x.png",
		"https://user:pw@sfunpay.com/x.png",
		"javascript:alert(1)",
		"data:image/png;base64,AAAA",
	} {
		if _, err := c.FetchImage(ctx, bad); !errors.Is(err, ErrImageNotAllowed) {
			t.Errorf("%q: want ErrImageNotAllowed, got %v", bad, err)
		}
	}
}

func TestImageHostAllowed(t *testing.T) {
	c, err := New(Config{GoldenKey: "secretkey123"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"https://sfunpay.com/s/chat/vt/ks/a.jpg", "https://funpay.com/chat/image/1.png", "https://img.sfunpay.com/a.jpg"} {
		u, _ := url.Parse(ok)
		if !c.imageHostAllowed(u) {
			t.Errorf("%q rejected", ok)
		}
	}
}
