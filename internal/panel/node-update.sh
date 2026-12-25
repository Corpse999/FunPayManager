# Помощник обновления ноды FunPay Manager. Установщик ставит его на сервер и дописывает в начало REPO, INSTALL_DIR
# и PROJECT; запускает systemd (root), когда нода кладёт файл-запрос, и при загрузке сервера.
#
# Нода считается недоверенной: из запроса берётся только номер версии и время, адрес образа задан при установке.
# В статус (его читает нода) и в журнал попадают только постоянные тексты и проверенные номера версий.
#
# Фазы журнала: pull — нода работает; stop — остановлена, данные и compose прежние; switch — копия готова, включается
# новая версия; rollback — данные возвращаются из копии; restored — данные возвращены, осталось запустить прежнюю версию.
# Прерванное обновление (перезагрузка, сбой) доводится до конца или откатывается при следующем запуске.
# shellcheck shell=bash disable=SC2153
set -uo pipefail
umask 077
export LC_ALL=C # длина в байтах, диапазоны в шаблонах — только ASCII

HEALTH_TRIES=${HEALTH_TRIES:-60}  # проверок состояния после запуска
HEALTH_PAUSE=${HEALTH_PAUSE:-2}   # пауза между ними, с
SETTLE=${SETTLE:-10}              # сколько здоровая нода должна проработать без перезапуска, с
BAD_PAUSE=${BAD_PAUSE:-3}         # пауза после каждого запуска: иначе поток запросов занял бы процессор
STUCK_PAUSE=${STUCK_PAUSE:-60}    # то же, если вместо запроса лежит непустой каталог
RETRY_PAUSE=${RETRY_PAUSE:-10}    # пауза между попытками, с

REQUEST_TTL=600
KEEP_BACKUPS=2
OLD_RETRIES=4 # сколько раз systemd повторит запуск прежней версии, прежде чем помощник сдастся
SERVICE='fpm-node'
VOLUME="${PROJECT}_fpm-data"
BOX="${PROJECT}-update-box"
COMPOSE="$INSTALL_DIR/docker-compose.yml"
BACKUPS="$INSTALL_DIR/backups"
REQUEST="$INSTALL_DIR/update/in/request"
OUT="$INSTALL_DIR/update/out"
STATE="$INSTALL_DIR/update/state"
JOURNAL="$STATE/journal"

N='(0|[1-9][0-9]{0,5})'
VERSION_RE="^$N\\.$N\\.$N(-[0-9A-Za-z-]+(\\.[0-9A-Za-z-]+)*)?\$"
REQUEST_RE='^([0-9A-Za-z.-]{1,64}) ([1-9][0-9]{0,11})$'
JOURNAL_RE='^(pull|stop|switch|rollback|restored) ([0-9A-Za-z.-]{1,64}) ([0-9A-Za-z.-]{1,64}) ([1-9][0-9]{0,11}) (-|update-[0-9TZ]+-[0-9A-Za-z.-]+\.tar\.gz)$'

VERSION='' FROM='' REQUESTED=0 BACKUP='-'

log() { printf '%s\n' "$*"; }
valid_version() { [ "${#1}" -le 64 ] && [[ "$1" =~ $VERSION_RE ]]; }
flush() { sync -- "$@" 2>/dev/null || sync; }
dc() { timeout 300 docker compose -p "$PROJECT" -f "$COMPOSE" "$@" </dev/null; }

# status <running|done|failed> <шаг> [текст ошибки]
status() {
	local tmp="$OUT/.status.tmp"
	log "обновление до $VERSION: $1, шаг $2${3:+. $3}"
	{ printf '{"state":"%s","step":"%s","version":"%s","from":"%s","error":"%s","requested_at":%s,"updated_at":%s}\n' \
		"$1" "$2" "$VERSION" "$FROM" "${3:-}" "$REQUESTED" "$(date +%s)" >"$tmp" &&
		chmod 644 "$tmp" && mv -fT -- "$tmp" "$OUT/status.json"; } || log "не удалось записать статус"
}

set_phase() {
	printf '%s %s %s %s %s\n' "$1" "$VERSION" "$FROM" "$REQUESTED" "$BACKUP" >"$JOURNAL.tmp" &&
		flush "$JOURNAL.tmp" && mv -fT -- "$JOURNAL.tmp" "$JOURNAL" && flush "$STATE"
}

# finish <done|failed> <шаг> [текст]: сначала статус, потом журнал — обрыв между ними повторит только безопасную фазу.
finish() {
	status "$@"
	rm -f -- "$JOURNAL"
	flush "$STATE"
}

docker_alive() { timeout 20 docker info >/dev/null 2>&1; }

wait_docker() {
	local i
	for ((i = 0; i < 30; i++)); do
		docker_alive && return 0
		sleep "$RETRY_PAUSE"
	done
	log "Docker не отвечает"
	return 1
}

# ---- docker-compose.yml ----

# Версия из единственной строки image нашего файла. Изменённый вручную файл не трогаем.
read_compose() {
	local line n=0 prefix="    image: $REPO:"
	FROM=''
	while IFS= read -r line || [ -n "$line" ]; do
		[[ "$line" =~ ^[[:space:]]*image: ]] || continue
		n=$((n + 1))
		if [[ "$line" == "$prefix"* ]]; then FROM=${line#"$prefix"}; fi
	done <"$COMPOSE"
	[ "$n" = 1 ] && valid_version "$FROM" && return 0
	FROM=''
	return 1
}

write_compose() { # новая версия на основе прежнего файла
	local line prefix="    image: $REPO:"
	while IFS= read -r line || [ -n "$line" ]; do
		if [[ "$line" == "$prefix"* ]]; then line="$prefix$VERSION"; fi
		printf '%s\n' "$line" || return 1
	done <"$STATE/compose.prev" >"$STATE/compose.new" && install_compose "$STATE/compose.new"
}

install_compose() {
	cp -- "$1" "$COMPOSE.tmp" && chmod 644 "$COMPOSE.tmp" && flush "$COMPOSE.tmp" &&
		mv -fT -- "$COMPOSE.tmp" "$COMPOSE" && flush "$INSTALL_DIR"
}

# ---- нода ----

node_state() {
	local id
	id=$(dc ps -aq "$SERVICE" 2>/dev/null) || return 1
	id=${id%%$'\n'*}
	[ -n "$id" ] || return 1
	timeout 30 docker inspect -f '{{.State.Status}}/{{if .State.Health}}{{.State.Health.Status}}{{end}}/{{.RestartCount}}/{{.Id}}' "$id" 2>/dev/null
}

# Только при остановленной ноде: запрос прежней версии не должен отменить обновление, а её ссылки — увести запись новой.
clear_requests() {
	find "$STATE" -mindepth 1 -path "$STATE/req.*" -delete 2>/dev/null # не rm по маске: каталогов может накопиться много
	find "$INSTALL_DIR/update/in" -mindepth 1 -delete 2>/dev/null
}

stop_node() {
	dc stop >/dev/null || return 1
	[[ "$(node_state)" != running/* ]]
}

start_node() {
	local i st bad=0
	for i in 1 2 3; do # служба Docker могла перезапускаться
		dc up -d --remove-orphans >/dev/null && break
		[ "$i" -lt 3 ] || return 1
		sleep "$RETRY_PAUSE"
		wait_docker || return 1
	done
	for ((i = 0; i < HEALTH_TRIES; i++)); do
		st=$(node_state)
		case "$st" in
			running/healthy/*)
				sleep "$SETTLE"
				[ "$(node_state)" = "$st" ] && return 0
				bad=$((bad + 1))
				;;
			'') wait_docker || return 1 ;;
			running/unhealthy/* | restarting/* | exited/* | dead/*) bad=$((bad + 1)) ;;
		esac
		[ "$bad" -ge 5 ] && return 1
		sleep "$HEALTH_PAUSE"
	done
	return 1
}

# ---- копия данных ----

# box <доступ к тому> <программа> [аргументы…]: контейнер без сети и прав, от пользователя ноды.
# Журнал контейнера выключен: иначе Docker записал бы в него весь архив. Ошибки не выводятся: в них имена файлов, их задаёт нода.
box() {
	local volume=$1 prog=$2 rc
	shift 2
	docker rm -f "$BOX" >/dev/null 2>&1 </dev/null
	timeout 1800 docker run --rm -i --name "$BOX" --pull never --network none --read-only --user 10001:10001 \
		--cap-drop ALL --security-opt no-new-privileges --memory 256m --pids-limit 32 --log-driver none --no-healthcheck \
		-v "$VOLUME:/data$volume" --entrypoint "$prog" "$REPO:$VERSION" "$@" 2>/dev/null
	rc=$?
	docker rm -f "$BOX" >/dev/null 2>&1 </dev/null # по таймауту завершается только клиент, а не контейнер
	return "$rc"
}

# Без этих прав busybox tar не прочитал бы файлы или не смог бы распаковать их обратно. Чужие файлы не трогаем.
FIX_PERMS="find /data -user 10001 '(' -type d ! -perm -700 -o -type f ! -perm -600 ')' -exec chmod u+rwX '{}' ';'"

make_backup() {
	local tmp="$BACKUPS/.update.partial" name n
	docker volume inspect "$VOLUME" >/dev/null 2>&1 || return 1
	mkdir -p -m 700 -- "$BACKUPS" && chmod 700 "$BACKUPS" || return 1
	rm -f -- "$tmp"
	name="update-$(date -u +%Y%m%dT%H%M%SZ)-$FROM.tar.gz"
	box '' /bin/sh -c "$FIX_PERMS" </dev/null # не вышло — об этом скажет tar
	if [ -n "$(box :ro /bin/sh -c 'find /data -mindepth 1 -type d ! -user 10001' </dev/null | head -c 1)" ]; then
		log "в томе есть каталог другого пользователя: при откате его не удалить"
		return 1
	fi
	if box :ro /bin/tar -C /data -cf - . </dev/null | gzip -1 >"$tmp" &&
		n=$(gzip -dc -- "$tmp" | box :ro /bin/tar -tf - | grep -cx -e './vault.dat' -e './data.db') &&
		[ "$n" = 2 ] && flush "$tmp" && mv -fT -- "$tmp" "$BACKUPS/$name"; then
		flush "$BACKUPS"
		BACKUP=$name
		return 0
	fi
	rm -f -- "$tmp"
	return 1
}

# Метка «данные в томе могут быть неполными» с именем копии. Она важнее фазы журнала: тот мог не записаться.
mark_restoring() {
	[ -e "$STATE/restoring" ] && return 0
	printf '%s\n' "$BACKUP" >"$STATE/restoring.tmp" && flush "$STATE/restoring.tmp" &&
		mv -fT -- "$STATE/restoring.tmp" "$STATE/restoring" && flush "$STATE" && return 0
	rm -f -- "$STATE/restoring.tmp"
	return 1
}

# Пока есть restore-failed, ни обновление, ни установщик ноду не тронут. Переименование не требует места на диске.
mark_failed() {
	[ -e "$STATE/restoring" ] || return 0
	mv -fT -- "$STATE/restoring" "$STATE/restore-failed" && flush "$STATE"
}

restore_backup() {
	[ "$BACKUP" != - ] && gzip -t -- "$BACKUPS/$BACKUP" || return 1
	stop_node || return 1
	mark_restoring || return 1
	gzip -dc -- "$BACKUPS/$BACKUP" | box '' /bin/sh -c "$FIX_PERMS; find /data -mindepth 1 -delete && tar -xf - -C /data"
}

prune_backups() {
	local f keep left=$((KEEP_BACKUPS - 1)) files=("$BACKUPS"/update-[0-9]*T*Z-*.tar.gz) i
	keep=$(head -c 200 -- "$STATE/restore-failed" 2>/dev/null)
	for ((i = ${#files[@]} - 1; i >= 0; i--)); do # имена начинаются со времени: с конца идут новые
		f=${files[i]}
		[ -f "$f" ] && [ "${f##*/}" != "$BACKUP" ] && [ "${f##*/}" != "$keep" ] || continue
		if [ "$left" -gt 0 ]; then left=$((left - 1)); else rm -f -- "$f"; fi
	done
}

# ---- обновление ----

# Прежняя версия с прежним compose. Если она не запустилась, журнал остаётся в фазе, которую можно безопасно повторить,
# и systemd запускает помощника снова; после OLD_RETRIES повторов — отказ.
start_old() {
	local n
	if { [ "$(<"$STATE/compose.prev")" = "$(<"$COMPOSE")" ] || install_compose "$STATE/compose.prev"; } && start_node; then
		rm -f -- "$STATE/attempts"
		return 0
	fi
	n=$(head -c 1 -- "$STATE/attempts" 2>/dev/null)
	[[ "$n" =~ ^[1-9]$ ]] || n=0
	if [ "$n" -lt "$OLD_RETRIES" ]; then
		# Счётчик не записался — на диске нет места: повторяем, пока оно не появится.
		printf '%s\n' "$((n + 1))" >"$STATE/attempts" || log "не удалось записать счётчик попыток"
		log "прежняя версия не запустилась, следующая попытка — через полминуты"
		exit 1
	fi
	rm -f -- "$STATE/attempts"
	return 1
}

back_to_old() { # back_to_old <шаг> <причина>: данные и compose не менялись
	if start_old; then
		finish failed "$1" "$2 Нода работает на прежней версии."
	else
		finish failed "$1" "$2 Прежняя версия не запустилась: проверьте сервер."
	fi
}

start_restored() {
	rm -f -- "$STATE/restoring" "$STATE/restore-failed"
	if start_old; then
		finish failed start "Новая версия не запустилась. Возвращены прежняя версия и данные."
	else
		finish failed rollback "Новая версия не запустилась, прежняя с возвращёнными данными — тоже. Проверьте сервер."
	fi
	prune_backups
}

rollback() {
	local i
	set_phase rollback || log "не удалось записать журнал"
	status running rollback
	for i in 1 2 3; do
		wait_docker || exit 1 # systemd повторит с этой же фазы
		if restore_backup; then
			sync # данные должны оказаться на диске раньше, чем запись о том, что они возвращены
			set_phase restored || log "не удалось записать журнал"
			start_restored
			return
		fi
		[ "$i" = 3 ] || sleep "$RETRY_PAUSE"
	done
	docker_alive || exit 1
	if [ ! -e "$STATE/restoring" ] && [ ! -e "$STATE/restore-failed" ]; then # копия не читается или нода не остановилась: том не тронут
		install_compose "$STATE/compose.prev" || exit 1 # нет места на диске: systemd повторит с этой же фазы
		if start_node; then
			finish failed rollback "Новая версия не запустилась, вернуть данные из копии не удалось. Прежняя версия работает с текущими данными."
		else
			finish failed rollback "Новая версия не запустилась, вернуть данные из копии не удалось. Проверьте сервер."
		fi
		return
	fi
	# Данные могли вернуться не полностью. Ноду не запускаем: без vault.dat она создала бы пустое хранилище.
	dc stop >/dev/null
	install_compose "$STATE/compose.prev" || log "не удалось вернуть docker-compose.yml"
	mark_failed || exit 1 # без метки журнал удалять нельзя
	finish failed rollback "Не удалось вернуть данные из копии. Нода остановлена, восстановите копию вручную."
}

switch_version() {
	status running start
	if write_compose && start_node; then
		finish done start
		prune_backups
	else
		docker_alive || exit 1 # виновата не новая версия: systemd повторит с этой же фазы
		rollback
	fi
}

run_update() {
	local labels
	BACKUP='-'
	if ! read_compose; then
		status failed pull "Файл docker-compose.yml изменён вручную. Запустите команду установки из панели."
		return
	fi
	if [ -e "$STATE/restore-failed" ]; then
		status failed pull "Прошлое обновление не вернуло данные из копии. Сначала восстановите их на сервере: раздел «Обновление» в docs/deployment.md."
		return
	fi
	rm -f -- "$STATE/attempts"
	if [ "$VERSION" = "$FROM" ]; then
		status failed pull "Эта версия уже установлена."
		return
	fi
	if ! set_phase pull; then # раньше статуса: прерванное обновление без журнала выглядело бы идущим
		status failed pull "Не удалось записать файлы на сервере. Проверьте место на диске."
		return
	fi
	status running pull
	if ! timeout 1800 docker pull -q "$REPO:$VERSION" >/dev/null </dev/null; then
		finish failed pull "Не удалось скачать эту версию. Нода работает на прежней."
		return
	fi
	labels=$(timeout 30 docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}} {{index .Config.Labels "com.funpay-manager.node-update"}}' "$REPO:$VERSION" 2>/dev/null)
	if [ "$labels" != "$VERSION 1" ]; then
		finish failed pull "Эта версия не поддерживает обновление из панели. Нода работает на прежней."
		return
	fi
	status running backup
	if ! { cp -- "$COMPOSE" "$STATE/compose.prev" && flush "$STATE/compose.prev" && set_phase stop; }; then
		finish failed backup "Не удалось записать файлы на сервере. Нода работает на прежней версии."
		return
	fi
	if ! stop_node; then
		back_to_old backup "Не удалось остановить ноду."
	elif ! clear_requests; then
		back_to_old backup "Не удалось очистить каталог запросов."
	elif ! make_backup; then
		back_to_old backup "Не удалось сделать копию данных: проверьте место на диске и владельца файлов в томе ноды."
	elif ! set_phase switch; then
		back_to_old backup "Не удалось записать файлы на сервере."
	else
		switch_version
	fi
}

recover() {
	local raw phase
	raw=$(head -c 512 -- "$JOURNAL" 2>/dev/null)
	if ! [[ "$raw" =~ $JOURNAL_RE ]]; then
		log "журнал обновления повреждён, отложен в journal.bad"
		mark_failed && mv -fT -- "$JOURNAL" "$JOURNAL.bad" || exit 1
		return
	fi
	phase=${BASH_REMATCH[1]} VERSION=${BASH_REMATCH[2]} FROM=${BASH_REMATCH[3]}
	REQUESTED=${BASH_REMATCH[4]} BACKUP=${BASH_REMATCH[5]}
	log "обновление до $VERSION было прервано (фаза $phase), продолжаю"
	rm -f -- "$BACKUPS/.update.partial"
	if [ "$phase" = switch ] && [ -e "$STATE/restoring" ]; then phase=rollback; fi # фаза rollback не записалась
	case "$phase" in
		pull) finish failed pull "Обновление прервалось до начала установки. Нода работает на прежней версии." ;;
		stop) back_to_old backup "Обновление прервалось." ;;
		switch) switch_version ;;
		rollback) rollback ;;
		restored) start_restored ;;
	esac
}

# Запрос сначала переносится в каталог, куда нода писать не может: rename не идёт по ссылке и не ждёт FIFO.
# Рекурсивно удалять то, чем управляет работающая нода, нельзя: подменив каталог ссылкой, она увела бы rm в чужие файлы.
# Непустой каталог поэтому остаётся на месте до clear_requests.
take_request() {
	local raw='' now tmp
	if [ -d "$REQUEST" ] && [ ! -L "$REQUEST" ]; then
		rmdir -- "$REQUEST" 2>/dev/null
	elif tmp=$(mktemp -d "$STATE/req.XXXXXX"); then
		if mv -fT -- "$REQUEST" "$tmp/request" 2>/dev/null && [ -f "$tmp/request" ] && [ ! -L "$tmp/request" ]; then
			raw=$(head -c 129 -- "$tmp/request" 2>/dev/null | tr '\0' '?'; printf .) # точка бережёт переводы строк в конце
			raw=${raw%.}
		fi
		rm -f -- "$tmp/request" 2>/dev/null
		rmdir -- "$tmp/request" "$tmp" 2>/dev/null
	fi
	now=$(date +%s)
	if [ "${#raw}" -le 128 ] && [[ "${raw%$'\n'}" =~ $REQUEST_RE ]]; then
		VERSION=${BASH_REMATCH[1]} REQUESTED=${BASH_REMATCH[2]}
		if valid_version "$VERSION" && [ $((now - REQUESTED)) -le "$REQUEST_TTL" ] && [ $((REQUESTED - now)) -le 60 ]; then
			return 0
		fi
	fi
	log "запрос на обновление отклонён: неверный формат или устарел"
	return 1
}

main() {
	cd "$INSTALL_DIR" && : >>"$STATE/lock" || { sleep "$RETRY_PAUSE"; exit 1; }
	exec 9>>"$STATE/lock"
	flock -w 600 9 || exit 0 # идёт установка; запрос на месте, systemd запустит помощника снова
	if [ -e "$JOURNAL" ]; then
		wait_docker || exit 1 # ничего не тронуто, systemd повторит
		recover
	fi
	if [ -e "$REQUEST" ] || [ -L "$REQUEST" ]; then
		if take_request; then run_update; fi
	fi
	exec 9>&- # в паузе блокировка свободна: иначе поток запросов не пустил бы установщик
	if [ -d "$REQUEST" ] && [ ! -L "$REQUEST" ]; then sleep "$STUCK_PAUSE"; else sleep "$BAD_PAUSE"; fi
}

main
exit 0
