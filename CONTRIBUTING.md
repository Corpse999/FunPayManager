# Участие в разработке

Спасибо за интерес к проекту! Здесь описано, как собрать FunPay Manager из исходников, запустить тесты
и прислать изменения.

- Нашли ошибку или хотите предложить идею — создайте [issue](https://github.com/Corpse999/FunPayManager/issues). Для ошибки укажите версию панели и ноды,
  шаги воспроизведения и вывод `docker compose logs --tail 50` (без содержимого `.env`).
- Нашли уязвимость — **не** создавайте публичный issue, следуйте [SECURITY.md](SECURITY.md).
- Хотите написать плагин — для этого не нужно собирать приложение: смотрите [руководство по плагинам](plugins/README.md).

## Как устроен репозиторий

Репозиторий состоит из двух Go-модулей:

| Модуль | Каталог | Что внутри |
| --- | --- | --- |
| `funpay-manager` | корень | нода и общий код; собирается без CGO под Linux, Windows и macOS |
| `funpay-manager/panel` | `panel/` | десктопная панель на [Wails v2](https://wails.io) и React; общий код берёт из корня через `replace` |

```
cmd/fpm-node/        точка входа ноды
internal/
  nodeapi/           контракт панель ↔ нода: формат SECRET_KEY, mTLS, протокол
  node/              HTTP API ноды
  panel/             логика панели: серверы, подключения, установщик ноды
  core/              ядро ноды: аккаунты, события, журнал
  funpay/            работа с сайтом FunPay
  plugins/           менеджер и песочница плагинов
  accounts/ store/ vault/   аккаунты, SQLite, зашифрованное хранилище
panel/               десктопная панель (Wails + React + TypeScript)
plugins/             встроенные плагины, SDK и шаблон для разработчиков
deploy/              docker-compose для ручной установки ноды
```

## Требования

- [Go](https://go.dev/dl/) 1.26+
- [Docker](https://docs.docker.com/get-docker/) — для сборки образа ноды
- Для панели: Windows 10/11, WebView2 Runtime, [Node.js](https://nodejs.org/) 22+ и Wails CLI:

  ```powershell
  go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.2
  ```

## Нода

Из корня репозитория:

```sh
go test ./...                                     # тесты
docker build -t funpay-manager-node:latest .      # образ ноды
```

Панель, собранная из исходников, предлагает установить именно этот локальный образ `funpay-manager-node:latest`,
поэтому собирать его нужно на том сервере, где будет работать нода (см. [развёртывание](docs/deployment.md)).

Переменные окружения ноды:

| Переменная | По умолчанию | Назначение |
| --- | --- | --- |
| `SECRET_KEY` | — | ключ ноды из панели |
| `SECRET_KEY_FILE` | — | путь к файлу с ключом вместо `SECRET_KEY` (Docker secrets) |
| `NODE_PORT` | `7443` | порт API ноды |
| `DATA_DIR` | `/data` | каталог данных |

## Панель

```powershell
cd panel\frontend
npm ci
cd ..
wails build        # -> panel\build\bin\FunpayManager.exe
wails dev          # режим разработки с горячей перезагрузкой интерфейса
```

Если вы меняете методы `App` в `panel/app.go` или типы, которые уходят в интерфейс, перегенерируйте биндинги:
`wails generate module` в каталоге `panel`.

Строгая Content-Security-Policy в `panel/frontend/index.html` рассчитана на готовую сборку и может мешать
горячей перезагрузке в `wails dev`.

## Перед pull request

Те же проверки запускает CI:

```sh
gofmt -l cmd internal plugins panel/*.go   # пустой вывод
go vet ./...
go test ./...
cd panel && go vet ./...
```

И для интерфейса: `npm run build` в `panel/frontend` (проверка типов и сборка).

Правила:

- Одно изменение — один pull request. Опишите, что и зачем меняется и как вы это проверили.
- Новое поведение покрывайте тестами. Не ослабляйте и не удаляйте существующие тесты.
- Изменения в `internal/nodeapi`, `internal/vault`, `internal/node`, песочнице плагинов и разборе пользовательского
  ввода влияют на безопасность: опишите в pull request возможные риски.
- Несовместимое изменение протокола между панелью и нодой требует увеличить `ProtocolVersion` в `internal/nodeapi`.
- Не коммитьте `.env`, SECRET_KEY, `golden_key`, базы данных и `vault.dat`.

Отправляя pull request, вы соглашаетесь распространять свой вклад на условиях [лицензии MIT](LICENSE).
