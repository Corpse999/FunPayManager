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
UPDATE_DIR="$INSTALL_DIR/update"
UPDATE_UNIT='funpay-node-update'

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
UPDATE_PAUSED=0 # приём запросов на обновление остановлен на время установки
LOCK_WAIT=${LOCK_WAIT:-1200}
NODE_STOPPED=0 # работавшая нода остановлена и ещё не запущена
restore_tty() { if [ -n "$TTY_SAVED" ]; then stty "$TTY_SAVED" </dev/tty 2>/dev/null || true; TTY_SAVED=''; fi; }
cleanup() {
	local note=''
	restore_tty
	if [ "$NODE_STOPPED" = 1 ]; then
		NODE_STOPPED=0
		note="Установка не завершена. Нода запущена снова."
		dc up -d >/dev/null 2>&1 || note="Установка не завершена, нода остановлена. Запустите её: cd $INSTALL_DIR && docker compose up -d"
	fi
	if [ "$UPDATE_PAUSED" = 1 ]; then UPDATE_PAUSED=0; systemctl start "$UPDATE_UNIT.path" >/dev/null 2>&1 || true; fi
	if [ "${#TMP_FILES[@]}" -gt 0 ]; then rm -f -- "${TMP_FILES[@]}" 2>/dev/null || true; fi
	if [ -n "$note" ]; then warn "$note" 2>/dev/null || true; fi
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

# Обновление из панели и установка не должны менять ноду одновременно: блокировка держится до конца установки.
check_update_idle() {
	local state="$UPDATE_DIR/state" busy="сейчас идёт обновление ноды из панели. Дождитесь его окончания и запустите команду заново."
	[ -d "$state" ] && command -v flock >/dev/null 2>&1 || return 0
	# Сначала перестаём принимать новые запросы: иначе их поток мог бы не пускать установщик сколько угодно.
	if systemctl stop "$UPDATE_UNIT.path" >/dev/null 2>&1; then UPDATE_PAUSED=1; fi
	exec 8>>"$state/lock"
	if ! flock -w 1 8; then
		say "Идёт обновление ноды из панели, жду его окончания…"
		flock -w "$LOCK_WAIT" 8 || die "$busy"
	fi
	if [ -e "$state/journal" ] && [ -f "$UPDATE_DIR/helper.sh" ]; then
		say "Прошлое обновление из панели прервалось, завершаю его…"
		flock -u 8
		local i
		for i in 1 2 3 4 5 6; do # помощник сдаётся после нескольких неудачных запусков прежней версии
			[ -e "$state/journal" ] || break
			bash "$UPDATE_DIR/helper.sh" || true
		done
		flock -w 5 8 || die "$busy"
		[ ! -e "$state/journal" ] || die "не удалось завершить прошлое обновление. Проверьте Docker и запустите команду заново."
	fi
	if [ -e "$state/restore-failed" ]; then
		warn "Прошлое обновление не смогло вернуть данные ноды из копии: $INSTALL_DIR/backups/$(head -c 200 "$state/restore-failed")"
		die "восстановите копию (раздел «Восстановление из копии» в docs/deployment.md), затем удалите файл $state/restore-failed."
	fi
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
	if [ -d "$INSTALL_DIR/backups" ]; then warn "Копии данных, сделанные при обновлениях, остались в $INSTALL_DIR/backups: удалите их, если они не нужны."; fi
}

# Нода, развёрнутая вручную, хранит данные в томе с другим именем: новая установка их не увидит.
check_other_node() {
	local vols
	vols=$(docker volume ls -q 2>/dev/null | grep -E '_fpm(-node)?-data$' || true)
	if [ -z "$vols" ] && ! docker container inspect funpay-manager-node >/dev/null 2>&1; then return 0; fi
	warn "На сервере есть другая нода FunPay Manager, развёрнутая вручную${vols:+ (данные в томе ${vols//$'\n'/, })}."
	warn "Её аккаунты и плагины в новую ноду не перейдут. Старые данные установщик не удаляет."
	ask "Чтобы продолжить и получить пустую ноду, введите слово «продолжить»:"
	[ "$REPLY" = "продолжить" ] || die "установка отменена, данные не тронуты. Как обновить ноду, развёрнутую вручную: раздел «Обновление» в docs/deployment.md."
}

# Данные ноды зашифрованы её ключом: с другим ключом том не откроется.
check_previous() {
	if ! volume_exists; then
		check_other_node
		return 0
	fi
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

helper_text() {
	cat <<'FPM_HELPER_EOF'
__NODE_HELPER__
FPM_HELPER_EOF
}

put_file() { # put_file <путь> <права>: содержимое из stdin, замена целиком
	local tmp
	tmp=$(mktemp "$1.XXXXXX") || return 1
	TMP_FILES+=("$tmp")
	cat >"$tmp" && chmod "$2" "$tmp" && mv -fT -- "$tmp" "$1"
}

remove_helper() {
	if command -v systemctl >/dev/null 2>&1; then
		systemctl disable --now "$UPDATE_UNIT.path" "$UPDATE_UNIT.service" >/dev/null 2>&1 || true
	fi
	rm -f -- "/etc/systemd/system/$UPDATE_UNIT.path" "/etc/systemd/system/$UPDATE_UNIT.service" "$UPDATE_DIR/helper.sh"
	if [ -d /run/systemd/system ]; then systemctl daemon-reload >/dev/null 2>&1 || true; fi
}

write_units() {
	# PathExistsGlob, а не PathExists: тот идёт по ссылке, и нода узнавала бы, какие пути есть на сервере.
	put_file "/etc/systemd/system/$UPDATE_UNIT.path" 644 <<-EOF || return 1
		[Unit]
		Description=FunPay Manager: запрос на обновление ноды

		[Path]
		PathExistsGlob=$UPDATE_DIR/in/request

		[Install]
		WantedBy=multi-user.target
	EOF
	# Служба запускается и при загрузке: доводит до конца обновление, прерванное выключением сервера.
	put_file "/etc/systemd/system/$UPDATE_UNIT.service" 644 <<-EOF || return 1
		[Unit]
		Description=FunPay Manager: обновление ноды
		Wants=network-online.target
		After=network-online.target docker.service
		StartLimitIntervalSec=0

		[Service]
		Type=simple
		Environment=HOME=/root
		ExecStart=/bin/bash $UPDATE_DIR/helper.sh
		Restart=on-failure
		RestartSec=30

		[Install]
		WantedBy=multi-user.target
	EOF
	systemctl daemon-reload && systemctl reset-failed "$UPDATE_UNIT.path" "$UPDATE_UNIT.service" >/dev/null 2>&1 || true
	systemctl enable "$UPDATE_UNIT.service" >/dev/null 2>&1 && systemctl enable --now "$UPDATE_UNIT.path" >/dev/null 2>&1
}

# Прежняя нода могла оставить запрос на свою версию или ссылки. Убирать их можно, только когда она остановлена.
clear_requests() {
	local ids stop_error="не удалось остановить прежнюю ноду. Проверьте Docker и запустите команду заново."
	ids=$(dc ps -aq 2>/dev/null) || die "$stop_error"
	if [ -n "$ids" ]; then # при первой установке контейнеров ещё нет
		if [ -n "$(dc ps -q 2>/dev/null)" ]; then NODE_STOPPED=1; fi
		dc stop >/dev/null 2>&1 || die "$stop_error"
	fi
	find "$UPDATE_DIR/state" -mindepth 1 -path "$UPDATE_DIR/state/req.*" -delete || die "не удалось очистить $UPDATE_DIR/state."
	find "$UPDATE_DIR/in" -mindepth 1 -delete || die "не удалось очистить $UPDATE_DIR/in."
}

# Помощник для кнопки «Обновить» в панели. Нода видит только каталог запросов (in) и статус (out, только чтение).
install_helper() {
	local c missing='' repo
	mkdir -p "$UPDATE_DIR/in" "$UPDATE_DIR/out" "$UPDATE_DIR/state"
	chown 10001:10001 "$UPDATE_DIR/in"
	chmod 700 "$UPDATE_DIR" "$UPDATE_DIR/in" "$UPDATE_DIR/state"
	chmod 755 "$UPDATE_DIR/out"
	clear_requests
	rm -f -- "$UPDATE_DIR/out/helper" "$UPDATE_DIR/out/status.json"
	if ! [[ "$NODE_IMAGE" =~ ^ghcr\.io/[a-z0-9._-]+/funpay-manager-node:[0-9][0-9A-Za-z.-]*$ ]]; then
		remove_helper
		warn "Образ собран из исходников: кнопка «Обновить» в панели для этой ноды работать не будет."
		return 0
	fi
	for c in systemctl flock timeout tar gzip find; do
		command -v "$c" >/dev/null 2>&1 || missing="$missing $c"
	done
	if [ -n "$missing" ] || [ ! -d /run/systemd/system ]; then
		remove_helper
		warn "На сервере нет systemd или команд:${missing:- —}. Кнопка «Обновить» в панели для этой ноды работать не будет."
		return 0
	fi
	repo=${NODE_IMAGE%:*}
	if { printf "REPO='%s'\nINSTALL_DIR='%s'\nPROJECT='%s'\n" "$repo" "$INSTALL_DIR" "$PROJECT"; helper_text; } |
		put_file "$UPDATE_DIR/helper.sh" 700 && write_units && printf '1\n' | put_file "$UPDATE_DIR/out/helper" 644; then
		ok "Обновление из панели включено."
	else
		remove_helper
		warn "Не удалось включить обновление из панели. Нода будет работать, обновляйте её командой установки."
	fi
}

start_node() {
	cd "$INSTALL_DIR"
	dc up -d --remove-orphans || die "не удалось запустить контейнер."
	NODE_STOPPED=0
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
	check_update_idle
	prepare_image
	read_config
	check_previous
	write_files
	install_helper
	UPDATE_PAUSED=0 # помощник уже включён заново или снят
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
