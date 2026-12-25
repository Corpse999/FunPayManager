// Команда fpm-node — серверная нода FunPay Manager: без интерфейса крутит аккаунты и плагины
// и отдаёт панели API по mTLS (см. internal/nodeapi). Предназначена для запуска в Docker.
//
// Переменные окружения:
//
//	SECRET_KEY       ключ ноды из панели (или SECRET_KEY_FILE — путь к файлу с ним, для docker secrets)
//	NODE_PORT        порт API (по умолчанию 7443)
//	DATA_DIR         каталог данных (по умолчанию /data)
//
// Аргумент healthcheck — проверка для HEALTHCHECK Docker: TCP-подключение к порту на localhost.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/node"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
	bundled "funpay-manager/plugins"
)

const (
	defaultDataDir = "/data"
	updateDir      = "/update" // каталоги in и out монтирует docker-compose.yml из панели
	// wrongPasswordText — текст core для vault.ErrWrongPassword (core отдаёт ошибки уже как русский текст).
	wrongPasswordText = "Неверный мастер-пароль"
)

func main() {
	// Процессы плагинов — тот же бинарник: должны уйти до любой другой работы.
	if plugins.MaybeRunHost() {
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	log.SetOutput(os.Stdout)
	if err := run(); err != nil {
		log.Printf("ошибка: %v", err)
		os.Exit(1)
	}
}

func port() (int, error) {
	s := strings.TrimSpace(os.Getenv("NODE_PORT"))
	if s == "" {
		return nodeapi.DefaultPort, nil
	}
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, errors.New("NODE_PORT должен быть числом от 1 до 65535")
	}
	return p, nil
}

func healthcheck() int {
	p, err := port()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)), 3*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "порт ноды недоступен")
		return 1
	}
	_ = conn.Close()
	return 0
}

// readSecret берёт SECRET_KEY из окружения или из файла SECRET_KEY_FILE и убирает переменные из окружения,
// чтобы они не попали в дочерние процессы.
func readSecret() (string, error) {
	v, file := os.Getenv("SECRET_KEY"), os.Getenv("SECRET_KEY_FILE")
	_ = os.Unsetenv("SECRET_KEY")
	_ = os.Unsetenv("SECRET_KEY_FILE")
	if strings.TrimSpace(v) != "" {
		return v, nil
	}
	if file == "" {
		return "", errors.New("не задан SECRET_KEY (или SECRET_KEY_FILE): скопируйте ключ ноды из панели")
	}
	f, err := os.Open(file)
	if err != nil {
		return "", errors.New("не удалось открыть файл SECRET_KEY_FILE")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return "", errors.New("не удалось прочитать файл SECRET_KEY_FILE")
	}
	return string(b), nil
}

func run() error {
	raw, err := readSecret()
	if err != nil {
		return err
	}
	sk, err := nodeapi.DecodeSecretKey(raw)
	if err != nil {
		return err
	}
	raw = ""
	tlsCfg, err := sk.ServerTLS()
	if err != nil {
		return errors.New("SECRET_KEY: не удалось подготовить TLS")
	}
	p, err := port()
	if err != nil {
		return err
	}
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = defaultDataDir
	}

	hub := node.NewHub()
	c, err := core.New(core.Config{Dir: dir, SeedPlugins: bundled.FS, Emit: hub.Emit})
	if err != nil {
		return fmt.Errorf("каталог данных %s: %w", dir, err)
	}
	if c.VaultExists() {
		if err := c.Unlock(sk.DataPassword()); err != nil {
			if err.Error() == wrongPasswordText {
				return fmt.Errorf("SECRET_KEY не подходит к данным в DATA_DIR (%s)", dir)
			}
			return fmt.Errorf("не удалось открыть данные ноды: %w", err)
		}
	} else if err := c.CreateVault(sk.DataPassword()); err != nil {
		return fmt.Errorf("не удалось создать данные ноды: %w", err)
	}

	ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
	if err != nil {
		c.Shutdown()
		return fmt.Errorf("не удалось занять порт %d: %w", p, err)
	}
	srv := node.New(c, hub, sk.NodeID, updateDir).HTTPServer(ln.Addr().String(), tlsCfg)
	log.Printf("нода %s (версия %s) слушает порт %d, данные: %s", sk.NodeID, nodeapi.Version, p, dir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- node.Serve(srv, ln) }()

	var serveErr error
	select {
	case <-ctx.Done():
		log.Print("получен сигнал остановки, завершаюсь")
	case serveErr = <-errc:
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := node.Shutdown(sctx, srv); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("остановка HTTP: %v", err)
	}
	c.Shutdown()
	log.Print("нода остановлена")
	if serveErr != nil {
		return fmt.Errorf("HTTP-сервер: %w", serveErr)
	}
	return nil
}
