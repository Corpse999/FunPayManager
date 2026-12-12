#!/usr/bin/env bash
# Установщик ноды FunPay Manager. Панель встраивает этот файл в «Команду установки»,
# подставляя __NODE_IMAGE__ и __COMPOSE_B64__ (docker-compose.yml в base64).
# Секретов в скрипте нет: SECRET_KEY приходит в «Конфигурации установки», которую скрипт
# читает со скрытым вводом с терминала (не попадает в историю shell, аргументы процессов и логи).
set -euo pipefail
umask 077

NODE_IMAGE='__NODE_IMAGE__'
COMPOSE_B64='__COMPOSE_B64__'
INSTALL_DIR='/opt/funpay-node'
PROJECT='funpay-node'
VOLUME="${PROJECT}_fpm-data"
SERVICE='fpm-node'

c_red=$'\e[31m'; c_grn=$'\e[32m'; c_ylw=$'\e[33m'; c_off=$'\e[0m'
[ -t 1 ] || { c_red=''; c_grn=''; c_ylw=''; c_off=''; }
CONFIG_ASKED=0
say()  { printf '%s\n' "$*"; }
ok()   { printf '%s✓%s %s\n' "$c_grn" "$c_off" "$*"; }
warn() { printf '%s!%s %s\n' "$c_ylw" "$c_off" "$*" >&2; }
die()  {
	printf '%sОшибка:%s %s\n' "$c_red" "$c_off" "$*" >&2
	if [ "$CONFIG_ASKED" = 0 ]; then
		printf '%s\n' "Конфигурацию установки в терминал не вставляйте: исправьте ошибку и запустите команду установки заново." >&2
	fi
	exit 1
}

# docker compose только с нашим файлом: посторонние compose.yaml и *.override.yml в каталоге не подхватываются.
dc() { docker compose -p "$PROJECT" -f "$INSTALL_DIR/docker-compose.yml" "$@"; }

# Есть ли управляющий терминал (а не просто доступный на чтение /dev/tty).
has_tty() { { : </dev/tty; } 2>/dev/null; }

# Ответ пользователя всегда читаем с терминала, даже если stdin занят.
ask() { # ask "вопрос" → ответ в $REPLY
	REPLY=''
	if has_tty; then
		printf '%s ' "$1" >/dev/tty
		IFS= read -r REPLY </dev/tty || REPLY=''
	fi
}

TTY_SAVED=''
TMP_FILES=()
restore_tty() { if [ -n "$TTY_SAVED" ]; then stty "$TTY_SAVED" </dev/tty 2>/dev/null || true; TTY_SAVED=''; fi; }
cleanup() {
	restore_tty
	if [ "${#TMP_FILES[@]}" -gt 0 ]; then rm -f -- "${TMP_FILES[@]}" 2>/dev/null || true; fi
}
trap cleanup EXIT
trap 'cleanup; printf "\n"; exit 130' INT TERM

check_system() {
	[ "$(uname -s)" = Linux ] || die "нода ставится только на Linux."
	[ "$(id -u)" -eq 0 ] || die "запустите от root: выполните sudo -i и вставьте команду ещё раз."
	has_tty || die "нужен интерактивный терминал: подключитесь по SSH (ssh -t) и вставьте команду в консоль."
	local c
	for c in base64 gunzip grep; do
		command -v "$c" >/dev/null 2>&1 || die "не найдена команда $c."
	done
	if [ -L "$INSTALL_DIR" ]; then die "$INSTALL_DIR — символическая ссылка; удалите её и запустите установку заново."; fi
	if [ -e "$INSTALL_DIR" ]; then
		[ -d "$INSTALL_DIR" ] || die "$INSTALL_DIR существует и не является каталогом."
		[ "$(stat -c %u "$INSTALL_DIR")" = 0 ] || die "каталог $INSTALL_DIR принадлежит не root."
	fi
}

ensure_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		warn "Docker не установлен."
		ask "Установить Docker официальным скриптом с get.docker.com? [Y/n]"
		case "$REPLY" in [nNнН]*) die "без Docker нода не запустится. Установите его: https://docs.docker.com/engine/install/" ;; esac
		command -v curl >/dev/null 2>&1 || die "нужен curl для установки Docker (apt install curl)."
		local tmp
		tmp=$(mktemp)
		TMP_FILES+=("$tmp")
		curl -fsSL https://get.docker.com -o "$tmp" || die "не удалось скачать установщик Docker."
		sh "$tmp" || die "установка Docker не удалась."
		if command -v systemctl >/dev/null 2>&1; then systemctl enable --now docker >/dev/null 2>&1 || true; fi
	fi
	docker info >/dev/null 2>&1 || die "Docker не отвечает. Запустите его: systemctl start docker"
	docker compose version >/dev/null 2>&1 || die "нет плагина Docker Compose. Установите пакет docker-compose-plugin."
	ok "Docker: $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo '?')"
}

prepare_image() {
	if [[ "$NODE_IMAGE" == */* ]]; then
		say "Скачиваю образ $NODE_IMAGE…"
		docker pull "$NODE_IMAGE" >/dev/null || die "не удалось скачать образ $NODE_IMAGE. Проверьте сеть и что пакет в GHCR публичный."
	elif ! docker image inspect "$NODE_IMAGE" >/dev/null 2>&1; then
		die "образ $NODE_IMAGE не найден. Панель собрана из исходников, поэтому образ нужно собрать на сервере: docker build -t $NODE_IMAGE . (см. docs/deployment.md)."
	fi
	ok "Образ: $NODE_IMAGE"
}

CFG_PORT=''
CFG_KEY=''

# Конфигурация: base64 от строк «FPM_INSTALL=1», «NODE_PORT=…», «SECRET_KEY=…».
# Разбирается построчно по белому списку; ничего из неё не выполняется и не подставляется в shell.
read_config() {
	local raw='' decoded line n=0
	CONFIG_ASKED=1
	say ""
	say "Вставьте «Конфигурацию установки» из панели и нажмите Enter (ввод скрыт):"
	TTY_SAVED=$(stty -g </dev/tty)
	# -icanon снимает лимит строки терминала (4095 байт): конфигурация длиннее.
	stty -echo -icanon min 1 time 0 </dev/tty
	IFS= read -r raw </dev/tty || true
	restore_tty
	say ""
	raw=${raw//[[:space:]]/}
	[ -n "$raw" ] || die "конфигурация не введена."
	[[ "$raw" =~ ^[A-Za-z0-9+/]+=*$ ]] || die "это не конфигурация установки: скопируйте блок «Конфигурация установки» целиком."
	if [[ "$raw" == eyJ* ]]; then
		die "это SECRET_KEY, а нужна «Конфигурация установки» (отдельный блок в окне установки)."
	fi
	decoded=$(printf '%s' "$raw" | base64 -d 2>/dev/null) || die "конфигурация повреждена: скопируйте её ещё раз целиком, одной строкой."
	while IFS= read -r line || [ -n "$line" ]; do
		line=${line%$'\r'}
		n=$((n + 1))
		case "$line" in
			'') ;;
			FPM_INSTALL=1) ;;
			FPM_INSTALL=*) die "конфигурация от более новой версии панели: обновите установщик из панели." ;;
			NODE_PORT=*) CFG_PORT=${line#NODE_PORT=} ;;
			SECRET_KEY=*) CFG_KEY=${line#SECRET_KEY=} ;;
			*) die "неизвестная строка $n в конфигурации: скопируйте её ещё раз целиком." ;;
		esac
	done < <(printf '%s\n' "$decoded")
	unset decoded raw
	[[ "$CFG_PORT" =~ ^[0-9]{1,5}$ ]] && [ "$CFG_PORT" -ge 1 ] && [ "$CFG_PORT" -le 65535 ] ||
		die "в конфигурации неверный порт."
	[[ "$CFG_KEY" =~ ^[A-Za-z0-9_-]{100,}$ ]] ||
		die "конфигурация неполная: она должна вставляться одной строкой. Скопируйте её из панели ещё раз кнопкой «Копировать»."
	ok "Конфигурация принята, порт $CFG_PORT."
}

volume_exists() { docker volume inspect "$VOLUME" >/dev/null 2>&1; }

remove_old_data() {
	if [ -f "$INSTALL_DIR/docker-compose.yml" ]; then
		dc down --remove-orphans >/dev/null 2>&1 || true
	fi
	local ids
	ids=$(docker ps -aq --filter "volume=$VOLUME")
	if [ -n "$ids" ]; then
		# shellcheck disable=SC2086
		docker rm -f $ids >/dev/null
	fi
	docker volume rm "$VOLUME" >/dev/null || die "не удалось удалить том $VOLUME."
	ok "Старые данные удалены."
}

# Данные ноды зашифрованы её ключом: с другим ключом том не откроется.
check_previous() {
	volume_exists || return 0
	local old_key=''
	if [ -f "$INSTALL_DIR/.env" ]; then
		old_key=$(grep -m1 '^SECRET_KEY=' "$INSTALL_DIR/.env" 2>/dev/null || true)
		old_key=${old_key#SECRET_KEY=}
	fi
	if [ -n "$old_key" ] && [ "$old_key" = "$CFG_KEY" ]; then
		ok "Найдена установка с тем же ключом: обновляю, данные сохраняются."
		return 0
	fi
	if [ -n "$old_key" ]; then
		warn "На сервере есть данные ноды с другим ключом (том $VOLUME), новым ключом их не открыть."
		warn "Если удалить их, пропадут аккаунты и плагины старой ноды на этом сервере."
		ask "Чтобы удалить старые данные и продолжить, введите слово «удалить»:"
		[ "$REPLY" = "удалить" ] || die "установка отменена, данные не тронуты."
		remove_old_data
		return 0
	fi
	warn "На сервере есть данные ноды (том $VOLUME), но неизвестно, каким ключом они зашифрованы."
	warn "Если это та же нода, данные откроются. Если другая — нода сообщит об этом при запуске."
	ask "Enter — сохранить данные и продолжить; «удалить» — стереть их (аккаунты и плагины пропадут):"
	if [ "$REPLY" = "удалить" ]; then
		remove_old_data
	else
		ok "Данные сохранены."
	fi
}

write_files() {
	if [ ! -d "$INSTALL_DIR" ]; then
		mkdir -p -m 700 "$INSTALL_DIR"
	fi
	chmod 700 "$INSTALL_DIR"
	local env_tmp compose_tmp
	env_tmp=$(mktemp "$INSTALL_DIR/.env.XXXXXX")
	TMP_FILES+=("$env_tmp")
	compose_tmp=$(mktemp "$INSTALL_DIR/.compose.XXXXXX")
	TMP_FILES+=("$compose_tmp")
	printf 'COMPOSE_PROJECT_NAME=%s\nNODE_PORT=%s\nSECRET_KEY=%s\n' "$PROJECT" "$CFG_PORT" "$CFG_KEY" >"$env_tmp"
	printf '%s' "$COMPOSE_B64" | base64 -d >"$compose_tmp" || die "установщик повреждён: скопируйте команду установки из панели заново."
	chmod 600 "$env_tmp"
	chmod 644 "$compose_tmp"
	mv -f "$env_tmp" "$INSTALL_DIR/.env"
	mv -f "$compose_tmp" "$INSTALL_DIR/docker-compose.yml"
	CFG_KEY=''
	ok "Файлы записаны в $INSTALL_DIR"
}

start_node() {
	cd "$INSTALL_DIR"
	dc up -d --remove-orphans || die "не удалось запустить контейнер."
	say "Жду, пока нода запустится…"
	local id status i logs
	for i in $(seq 1 45); do
		id=$(dc ps -aq "$SERVICE" 2>/dev/null || true)
		id=${id%%$'\n'*}
		status=''
		if [ -n "$id" ]; then
			status=$(docker inspect -f '{{.State.Status}}/{{if .State.Health}}{{.State.Health.Status}}{{end}}' "$id" 2>/dev/null || true)
		fi
		case "$status" in
			running/healthy) ok "Нода работает."; return 0 ;;
			running/unhealthy | exited/* | dead/*) break ;;
			restarting/*) [ "$i" -ge 5 ] && break ;;
		esac
		sleep 2
	done
	logs=$(dc logs --no-color --tail 30 "$SERVICE" 2>&1 || true)
	warn "Нода не запустилась. Последние строки журнала:"
	printf '%s\n' "$logs" >&2
	if [[ "$logs" == *"SECRET_KEY не подходит к данным"* ]]; then
		warn "Данные на сервере зашифрованы другим ключом. Чтобы стереть их и запустить ноду с чистыми данными:"
		warn "  cd $INSTALL_DIR && docker compose down -v && docker compose up -d"
	fi
	die "см. журнал выше: cd $INSTALL_DIR && docker compose logs"
}

main() {
	say "Установка ноды FunPay Manager"
	check_system
	ensure_docker
	prepare_image
	read_config
	check_previous
	write_files
	start_node
	say ""
	ok "Готово. Нода слушает порт $CFG_PORT/tcp."
	say "Откройте этот порт в фаерволе хостинга (Docker обходит правила ufw). Через минуту сервер в панели станет «В сети»."
	say ""
	say "Полезное:"
	say "  журнал:      cd $INSTALL_DIR && docker compose logs -f"
	say "  перезапуск:  cd $INSTALL_DIR && docker compose restart"
	say "  остановка:   cd $INSTALL_DIR && docker compose down"
}

main "$@"
