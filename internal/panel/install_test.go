package panel

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

var installCmdRe = regexp.MustCompile(`^bash -c "\$\(echo '([A-Za-z0-9+/=]+)' \| base64 -d \| gunzip\)"$`)

// unpackInstall достаёт скрипт из команды установки так же, как это сделает shell на сервере.
func unpackInstall(t *testing.T, cmd string) string {
	t.Helper()
	m := installCmdRe.FindStringSubmatch(cmd)
	if m == nil {
		t.Fatalf("неожиданный формат команды: %.120q", cmd)
	}
	gz, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallCommand(t *testing.T) {
	old := NodeImage
	t.Cleanup(func() { NodeImage = old })
	NodeImage = "ghcr.io/corpse999/funpay-manager-node:1.2.3"

	script := unpackInstall(t, installCommand())
	if strings.Contains(script, "\r") {
		t.Error("в скрипте CRLF")
	}
	if !strings.Contains(script, "\nNODE_IMAGE='ghcr.io/corpse999/funpay-manager-node:1.2.3'\n") {
		t.Error("образ не подставлен")
	}
	if strings.Contains(script, "='__NODE_IMAGE__'") || strings.Contains(script, "='__COMPOSE_B64__'") {
		t.Error("остались заглушки")
	}
	m := regexp.MustCompile(`\nCOMPOSE_B64='([A-Za-z0-9+/=]+)'\n`).FindStringSubmatch(script)
	if m == nil {
		t.Fatal("нет COMPOSE_B64")
	}
	compose, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil || string(compose) != composeText() {
		t.Fatalf("compose в скрипте не совпадает с composeText: %v", err)
	}
	if strings.Contains(script, "SECRET_KEY=eyJ") {
		t.Error("в команде установки не должно быть ключа")
	}

	if bash, err := exec.LookPath("bash"); err == nil {
		c := exec.Command(bash, "-n")
		c.Stdin = strings.NewReader(script)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v\n%s", err, out)
		}
	}
}

func TestInstallCommandRejectsBadImage(t *testing.T) {
	old := NodeImage
	t.Cleanup(func() { NodeImage = old })
	for _, img := range []string{"", "x'; rm -rf / #", "Image:UPPER", "a b", "-flag", "$(id)"} {
		NodeImage = img
		if c := installCommand(); c != "" {
			t.Errorf("образ %q принят", img)
		}
	}
}

func TestInstallConfig(t *testing.T) {
	cfg := installConfig("192.0.2.1:9000", "eyJabc_-")
	b, err := base64.StdEncoding.DecodeString(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := "FPM_INSTALL=1\nNODE_PORT=9000\nSECRET_KEY=eyJabc_-\n"; string(b) != want {
		t.Fatalf("config = %q", b)
	}
	if strings.HasPrefix(cfg, "eyJ") {
		t.Fatal("конфигурацию нельзя путать с SECRET_KEY: установщик различает их по префиксу eyJ")
	}
}
