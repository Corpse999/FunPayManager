package panel

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/nodeapi"
)

const (
	vaultServersKey = "servers"
	maxServerName   = 64
	maxServers      = 100
)

// serverRecord — запись сервера в vault.
type serverRecord struct {
	ID        string                   `json:"id"`
	Name      string                   `json:"name"`
	Address   string                   `json:"address"`
	Creds     nodeapi.PanelCredentials `json:"creds"`
	SecretKey string                   `json:"secret_key"`
	CreatedAt int64                    `json:"created_at"` // unix ms
	// Accounts — последний известный список аккаунтов сервера (без секретов): виден, пока сервер недоступен.
	Accounts []accounts.Public `json:"accounts,omitempty"`
}

// String/GoString не выводят ключи, если запись случайно залогируют.
func (r serverRecord) String() string {
	return "serverRecord{id:" + r.ID + ", name:" + r.Name + ", ***}"
}
func (r serverRecord) GoString() string { return r.String() }

var errBadAddress = errors.New("Адрес сервера: укажите host или host:port (IPv6 — в квадратных скобках), без схемы и пути")

// normalizeAddress приводит адрес к виду "host:port" (порт по умолчанию — nodeapi.DefaultPort).
func normalizeAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 300 || strings.ContainsAny(s, "/\\?#@ \t\r\n%") || strings.Contains(s, "://") {
		return "", errBadAddress
	}
	host, port := s, strconv.Itoa(nodeapi.DefaultPort)
	switch {
	case strings.HasPrefix(s, "["):
		end := strings.Index(s, "]")
		if end < 0 {
			return "", errBadAddress
		}
		host = s[1:end]
		rest := s[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return "", errBadAddress
			}
			port = rest[1:]
		}
		ip := net.ParseIP(host)
		if ip == nil || ip.To4() != nil && !strings.Contains(host, ":") {
			return "", errBadAddress
		}
	case strings.Count(s, ":") == 1:
		i := strings.Index(s, ":")
		host, port = s[:i], s[i+1:]
	case strings.Contains(s, ":"):
		return "", errBadAddress // IPv6 без скобок
	}
	if !validHost(host) {
		return "", errBadAddress
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || port != strconv.Itoa(n) {
		return "", errors.New("Адрес сервера: порт должен быть числом от 1 до 65535")
	}
	return net.JoinHostPort(host, port), nil
}

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
	}
	return true
}

func checkServerName(name string) (string, error) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > maxServerName {
		return "", errors.New("Название сервера: от 1 до 64 символов")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("Название сервера содержит недопустимые символы")
		}
	}
	return name, nil
}

func addressPort(addr string) string {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return strconv.Itoa(nodeapi.DefaultPort)
	}
	return p
}

func envText(addr, secret string) string {
	return "NODE_PORT=" + addressPort(addr) + "\nSECRET_KEY=" + secret + "\n"
}

// NodeImage — образ ноды в docker-compose.yml, который выдаёт панель. Релизная сборка задаёт образ из
// GitHub Container Registry той же версии: -ldflags "-X funpay-manager/internal/panel.NodeImage=ghcr.io/corpse999/funpay-manager-node:<версия>".
// По умолчанию (локальная сборка) — образ, собранный из Dockerfile этого репозитория.
var NodeImage = "funpay-manager-node:latest"

// imageFromRegistry сообщает, скачивается ли образ из реестра (иначе его нужно собрать на сервере).
func imageFromRegistry(image string) bool { return strings.Contains(image, "/") }

func composeText() string { return strings.Replace(composeTemplate, "{{IMAGE}}", NodeImage, 1) }

const composeTemplate = `services:
  fpm-node:
    image: {{IMAGE}}
    restart: unless-stopped
    env_file: .env
    ports:
      - "${NODE_PORT}:${NODE_PORT}"
    volumes:
      - fpm-data:/data
      - ./update/in:/update/in:z
      - ./update/out:/update/out:ro,z
    read_only: true
    tmpfs:
      - /tmp:size=64m,mode=1777,noexec,nosuid
    security_opt:
      - no-new-privileges:true
    cap_drop:
      - ALL
    mem_limit: 1g
    pids_limit: 256
    stop_grace_period: 30s
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"

volumes:
  fpm-data:
`

func nowMs() int64 { return time.Now().UnixMilli() }
