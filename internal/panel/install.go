package panel

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/base64"
	"regexp"
	"strings"
)

// nodeInstallScript — установщик ноды (node-install.sh). Панель отдаёт его внутри «Команды установки»,
// поэтому версия установщика всегда совпадает с версией панели и сервер ничего не скачивает с GitHub.
//
//go:embed node-install.sh
var nodeInstallScript string

// nodeUpdateScript — помощник обновления ноды (node-update.sh): установщик ставит его на сервер.
//
//go:embed node-update.sh
var nodeUpdateScript string

const (
	placeholderImage   = "NODE_IMAGE='__NODE_IMAGE__'"
	placeholderCompose = "COMPOSE_B64='__COMPOSE_B64__'"
	placeholderHelper  = "\n__NODE_HELPER__\n"
	helperEOF          = "FPM_HELPER_EOF" // конец текста помощника в установщике
	// installConfigVersion — версия формата «Конфигурации установки» (строка FPM_INSTALL=…).
	installConfigVersion = "1"
)

// imageRef — допустимая ссылка на образ: подставляется в shell-скрипт внутри одинарных кавычек.
var imageRef = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)

// installCommand — однострочная команда для терминала сервера, без секретов (одна для всех серверов):
// распаковывает установщик и запускает его. Пустая строка, если образ NodeImage недопустим.
func installCommand() string {
	if !imageRef.MatchString(NodeImage) {
		return ""
	}
	s := strings.ReplaceAll(nodeInstallScript, "\r\n", "\n")
	helper := strings.TrimRight(strings.ReplaceAll(nodeUpdateScript, "\r\n", "\n"), "\n")
	if strings.Count(s, placeholderImage) != 1 || strings.Count(s, placeholderCompose) != 1 ||
		strings.Count(s, placeholderHelper) != 1 || strings.Contains(helper, helperEOF) {
		return ""
	}
	s = strings.Replace(s, placeholderImage, "NODE_IMAGE='"+NodeImage+"'", 1)
	s = strings.Replace(s, placeholderCompose,
		"COMPOSE_B64='"+base64.StdEncoding.EncodeToString([]byte(composeText()))+"'", 1)
	s = strings.Replace(s, placeholderHelper, "\n"+helper+"\n", 1)

	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write([]byte(s)); err != nil {
		return ""
	}
	if err := zw.Close(); err != nil {
		return ""
	}
	return `bash -c "$(echo '` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `' | base64 -d | gunzip)"`
}

// installConfig — «Конфигурация установки» сервера: base64 от строк, которые установщик разбирает
// по белому списку. Содержит SECRET_KEY, поэтому секретна так же, как он.
func installConfig(addr, secret string) string {
	text := "FPM_INSTALL=" + installConfigVersion + "\nNODE_PORT=" + addressPort(addr) + "\nSECRET_KEY=" + secret + "\n"
	return base64.StdEncoding.EncodeToString([]byte(text))
}
