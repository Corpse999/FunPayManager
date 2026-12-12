// Package nodeapi — общий контракт панели (десктоп) и ноды (сервер в Docker):
// формат SECRET_KEY, взаимная TLS-аутентификация (mTLS) и протокол вызовов и событий.
//
// Схема доверия (как в Remnawave): при добавлении ноды панель генерирует две пары ключей:
//   - ключ и самоподписанный сертификат ноды (сервер TLS, имя ServerName);
//   - ключ и самоподписанный клиентский сертификат панели для этой ноды.
//
// В SECRET_KEY уходят ключ и сертификат ноды, ТОЛЬКО сертификат панели (без её ключа)
// и случайный ключ шифрования данных ноды. Панель хранит у себя ключ клиента и сертификат ноды.
// Обе стороны принимают ровно один сертификат собеседника (пиннинг), поэтому домен и
// публичный УЦ не нужны, а адрес сервера может быть любым.
package nodeapi

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// SecretVersion — версия формата SECRET_KEY.
	SecretVersion = 1
	// ServerName — имя в сертификате ноды; панель проверяет его вместо адреса сервера.
	ServerName = "fpm-node"
	// dataKeyLen — длина ключа шифрования данных ноды.
	dataKeyLen   = 32
	certValidity = 20 * 365 * 24 * time.Hour
	// maxSecretLen — предел длины SECRET_KEY (защита от мусора в переменной окружения).
	maxSecretLen = 64 << 10
)

var ErrBadSecret = errors.New("SECRET_KEY повреждён или имеет неверный формат")

// SecretKey — содержимое переменной SECRET_KEY ноды.
type SecretKey struct {
	V         int    `json:"v"`
	NodeID    string `json:"node_id"`
	NodeCert  string `json:"node_cert"`  // PEM, сертификат ноды
	NodeKey   string `json:"node_key"`   // PEM PKCS#8, ключ ноды
	PanelCert string `json:"panel_cert"` // PEM, клиентский сертификат панели (без ключа)
	DataKey   string `json:"data_key"`   // base64 (std), 32 байта: ключ шифрования данных ноды
}

// PanelCredentials — то, что панель хранит о ноде (в своём зашифрованном хранилище).
type PanelCredentials struct {
	NodeID     string `json:"node_id"`
	NodeCert   string `json:"node_cert"`   // PEM, ожидаемый сертификат ноды (пин)
	ClientCert string `json:"client_cert"` // PEM, клиентский сертификат панели
	ClientKey  string `json:"client_key"`  // PEM PKCS#8, ключ панели
}

// String/GoString не выводят ключи, если структуру случайно залогируют.
func (s SecretKey) String() string          { return "SecretKey{node_id:" + s.NodeID + ", ***}" }
func (s SecretKey) GoString() string        { return s.String() }
func (p PanelCredentials) String() string   { return "PanelCredentials{node_id:" + p.NodeID + ", ***}" }
func (p PanelCredentials) GoString() string { return p.String() }

// NewNode генерирует ключи новой ноды: SECRET_KEY для сервера и учётные данные для панели.
func NewNode() (SecretKey, PanelCredentials, error) {
	id := uuid.NewString()
	nodeCert, nodeKey, err := genCert("fpm-node "+id, x509.ExtKeyUsageServerAuth, []string{ServerName})
	if err != nil {
		return SecretKey{}, PanelCredentials{}, err
	}
	panelCert, panelKey, err := genCert("fpm-panel "+id, x509.ExtKeyUsageClientAuth, nil)
	if err != nil {
		return SecretKey{}, PanelCredentials{}, err
	}
	dk := make([]byte, dataKeyLen)
	if _, err := rand.Read(dk); err != nil {
		return SecretKey{}, PanelCredentials{}, err
	}
	sk := SecretKey{V: SecretVersion, NodeID: id, NodeCert: nodeCert, NodeKey: nodeKey, PanelCert: panelCert,
		DataKey: base64.StdEncoding.EncodeToString(dk)}
	pc := PanelCredentials{NodeID: id, NodeCert: nodeCert, ClientCert: panelCert, ClientKey: panelKey}
	return sk, pc, nil
}

func genCert(cn string, usage x509.ExtKeyUsage, dns []string) (certPEM, keyPEM string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
		DNSNames:              dns,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})), nil
}

// Encode упаковывает SECRET_KEY в одну строку (base64url без паддинга от JSON).
func (s SecretKey) Encode() (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DecodeSecretKey разбирает и проверяет SECRET_KEY.
func DecodeSecretKey(s string) (SecretKey, error) {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	if s == "" || len(s) > maxSecretLen {
		return SecretKey{}, ErrBadSecret
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return SecretKey{}, ErrBadSecret
	}
	var sk SecretKey
	if err := json.Unmarshal(b, &sk); err != nil {
		return SecretKey{}, ErrBadSecret
	}
	if sk.V != SecretVersion {
		return SecretKey{}, errors.New("SECRET_KEY другой версии: обновите ноду или панель")
	}
	if _, err := uuid.Parse(sk.NodeID); err != nil {
		return SecretKey{}, ErrBadSecret
	}
	if dk, err := base64.StdEncoding.DecodeString(sk.DataKey); err != nil || len(dk) != dataKeyLen {
		return SecretKey{}, ErrBadSecret
	}
	if _, err := sk.ServerTLS(); err != nil {
		return SecretKey{}, ErrBadSecret
	}
	return sk, nil
}

// DataPassword — пароль хранилища (vault) ноды, производный от ключа данных из SECRET_KEY.
func (s SecretKey) DataPassword() string { return "fpm-node-data:" + s.DataKey }

func parseCertPEM(p string) (*x509.Certificate, error) {
	blk, _ := pem.Decode([]byte(p))
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New("ожидался PEM-сертификат")
	}
	return x509.ParseCertificate(blk.Bytes)
}

// pinned возвращает проверку «у собеседника ровно этот сертификат».
func pinned(want *x509.Certificate) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].Raw, want.Raw) {
			return errors.New("сертификат собеседника не совпадает с ожидаемым")
		}
		return nil
	}
}

// ServerTLS — настройки TLS сервера ноды: только TLS 1.3 и только клиент с сертификатом панели.
func (s SecretKey) ServerTLS() (*tls.Config, error) {
	cert, err := tls.X509KeyPair([]byte(s.NodeCert), []byte(s.NodeKey))
	if err != nil {
		return nil, err
	}
	pc, err := parseCertPEM(s.PanelCert)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(pc)
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		Certificates:     []tls.Certificate{cert},
		ClientAuth:       tls.RequireAndVerifyClientCert,
		ClientCAs:        pool,
		VerifyConnection: pinned(pc),
	}, nil
}

// ClientTLS — настройки TLS панели для подключения к ноде: принимается только сертификат этой ноды.
func (p PanelCredentials) ClientTLS() (*tls.Config, error) {
	cert, err := tls.X509KeyPair([]byte(p.ClientCert), []byte(p.ClientKey))
	if err != nil {
		return nil, err
	}
	nc, err := parseCertPEM(p.NodeCert)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(nc)
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		Certificates:     []tls.Certificate{cert},
		RootCAs:          pool,
		ServerName:       ServerName,
		VerifyConnection: pinned(nc),
	}, nil
}
