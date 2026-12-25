// Package funpay - клиент сайта funpay.com. Официального API нет: пакет делает HTTP-запросы так же, как
// браузер (cookie golden_key + XHR-заголовки), и разбирает HTML/JSON-ответы. Протокол восстановлен по
// открытой библиотеке FunPayAPI (GPLv3; код не копировался, реализация своя) и по анонимно снятым
// публичным страницам.
//
// # Использование
//
//	c, err := funpay.New(funpay.Config{GoldenKey: key, ProxyURL: "socks5://u:p@host:1080"})
//	prof, err := c.Init(ctx)          // csrf_token, userID, имя; ErrUnauthorized при невалидном ключе
//	chats, err := c.Chats(ctx)
//	msgs, err := c.ChatHistory(ctx, chats[0].ID, 0)
//	err = c.SendMessage(ctx, chats[0].ID, "Здравствуйте!")
//	events, err := c.Poll(ctx)        // вызывать по таймеру на стороне приложения
//
// Один Client = один аккаунт = один http.Client (cookie jar, keep-alive, свой прокси). Методы безопасны для
// вызова из разных горутин; Poll сериализуется внутри.
//
// # Ошибки
//
//   - ErrUnauthorized: 401/403, либо страница гостя. Любой метод при ней один раз выполняет Init
//     (обновляет csrf_token) и повторяет запрос; если Init тоже вернул ErrUnauthorized - возвращается он.
//   - ErrRateLimited: HTTP 429 или ответ 401/403 с признаками капчи.
//   - *HTTPError: прочие не-2xx (поля Status, Method, Path без query и хоста).
//   - *ParseError: ответ получен, но разметка не соответствует ожиданиям.
//   - *MessageError, *LotSaveError (с FieldErrors), *RaiseError (с Wait): отказы сайта.
//   - ErrBodyTooLarge: тело ответа больше 10 МБ.
//   - Ошибки сети/таймаута: errors.Is(err, context.DeadlineExceeded / context.Canceled) работает.
//   - MaybeDone(err): POST ушёл, а подтверждения или отказа нет - сайт мог выполнить действие. Полностью поддержан
//     только в SendMessage и ReplyReview; методы лотов непонятный ответ 200 так не помечают.
//
// # Секреты
//
// golden_key и учётные данные прокси не попадают в тексты ошибок (URL запроса из *url.Error отбрасывается,
// известные секреты вычищаются из текста) и в fmt-вывод Config и Client (%v/%+v/%#v/%s). Для логирования адреса
// прокси используйте MaskProxyURL. Исходные значения хранятся только в cookie jar и transport.
//
// # Endpoints и откуда берутся данные
//
// Все запросы идут на BaseURL (по умолчанию https://funpay.com). "XHR" = заголовок X-Requested-With: XMLHttpRequest.
//
//	Init             GET  /                       HTML. body[data-app-data] (JSON): "csrf-token", "userId";
//	                                              .user-link-name - имя; .badge-trade / .badge-orders - счётчики;
//	                                              .badge-balance - баланс (если есть).
//	Chats            POST /runner/ (XHR)          form: objects=[{type:chat_bookmarks,id:userID,tag:<random>,data:false}],
//	                                              request=false, csrf_token. Ответ JSON: objects[type=chat_bookmarks].data.html;
//	                                              разбор a.contact-item[data-id,data-node-msg,data-name], класс unread,
//	                                              .media-user-name, .contact-item-message, .contact-item-time.
//	ChatHistory      GET  /chat/history?node=ID&last_message=N (XHR)   JSON chat.messages[{id,author,html}];
//	                                              в html: .chat-msg-text (или старое .message-text), .media-user-name a,
//	                                              .chat-msg-date[title], a.chat-img-link, .alert (системные, author=0).
//	SendMessage      POST /runner/ (XHR)          objects=[chat_node], request={action:"chat_message",
//	                                              data:{node,last_message:-1,content}}. Успех - непустой объект response без error.
//	MarkChatRead     POST /runner/ (XHR)          объект chat_node (как при открытом чате в браузере). НЕ ПРОВЕРЕНО.
//	Poll             POST /runner/ (XHR)          objects=[orders_counters, chat_bookmarks] с тегами из прошлого ответа;
//	                                              orders_counters.data={buyer,seller}.
//	MyLots           GET  /users/{id}/            .offer-list-title-container h3 a (ссылка /lots/NODE/ или /chips/NODE/),
//	                                              a.tc-item (id из href ?id= / ?offer= или data-offer), .tc-desc-text,
//	                                              .tc-price[data-s] + .unit, .tc-amount, .tc-server, .tc-side,
//	                                              .auto-dlv-icon; класс warning = неактивен.
//	GameIDForNode    GET  /lots/{node}/           [data-game] (нужен для RaiseLots). Публичная страница.
//	LotForm          GET  /lots/offerEdit?offer=ID (XHR)  HTML-форма form.form-offer-editor (либо JSON {html}); все input/
//	NewLotForm       GET  /lots/offerEdit?node=ID         textarea/select; label из label[for] / .form-group.
//	SaveLot          POST /lots/offerSave (XHR)   все поля формы urlencoded (+актуальный csrf_token, location=trade).
//	                                              Ответ JSON: error (строка) и/или errors ([[поле,текст],...] или {поле:текст}).
//	DeleteLot        POST /lots/offerSave (XHR)   csrf_token, offer_id, deleted=1.
//	RaiseLots        POST /lots/raise (XHR)       game_id, node_id, node_ids[]; ответ JSON {error,msg,wait,url} либо
//	                                              {modal} - окно с выбором разделов, тогда запрос повторяется.
//
// Правила разбора формы (LotForm): disabled-поля, кнопки и file-input пропускаются; неотмеченный checkbox не
// отправляется; radio собирается в одно поле с Options; select без selected отправляет первый option; select внутри
// скрытой .form-group пропускается (как в FunPayAPI). Порядок полей сохраняется.
//
// # Poll: что и когда считается событием
//
// Первый вызов запоминает состояние и возвращает только orders_counters (текущие счётчики). Дальше:
//
//   - new_message: у чата вырос data-node-msg (id последнего сообщения). Все сообщения, пришедшие с прошлого опроса,
//     берутся из ChatHistory (до 5 чатов за вызов) и выдаются по порядку: полный текст,
//     AuthorID, Author, Mine, MineKnown=true; у всех, кроме последнего, Missed=true. Больше 20 пропущенных на чат не
//     выдаётся (собственные сообщения и уведомления FunPay отбрасываются последними), а после перерыва дольше 10 минут - только последнее.
//     Если история не прочиталась или до чата не дошла очередь, последнее сообщение выдаётся по превью: MineKnown=true
//     (Mine=false), если чат непрочитан. Остальные выдаются, когда история прочитается, но каждое не позже 10 минут.
//     Превью с неизвестным автором или с номером заказа получает Pending=true и приходит из истории ещё раз.
//     Без data-node-msg остаётся только превью с MineKnown=false. Автоответчики обязаны проверять
//     MineKnown && !Mine && !Pending.
//   - chats_changed: чат появился впервые либо сменился признак unread или превью без нового сообщения.
//   - orders_counters / new_order: изменились счётчики; new_order - если вырос seller (активные продажи).
//     Это эвристика, конкретный заказ не определяется; события order_status нет.
//
// Состояние Poll (теги, счётчики, чаты) обновляется только после успешного разбора всего ответа; при ошибке
// следующий вызов увидит те же изменения. Битый a.contact-item пропускается (пишется в Config.Logf).
//
// # Протухший csrf_token
//
// В исходниках FunPayAPI/Cardinal явного признака протухшего csrf нет: единственный разбираемый статус - 403
// (UnauthorizedError). Поэтому reauth (один Init и один повтор) делается по 401/403; 400 или 200 с текстом ошибки
// на /runner/ и offerSave как признак протухшей сессии НЕ трактуются (будут *HTTPError / *LotSaveError / *MessageError).
// Параллельные 401 приводят к одному Init (счётчик поколений).
//
// # Транспорт
//
// Cookie golden_key помечается Secure, если BaseURL - https. Редиректы разрешены только на тот же хост и ту же
// схему, что и BaseURL. BaseURL с http допустим только для тестов (httptest); в приложении оставляйте значение по
// умолчанию. ImageURL сообщений принимается только со схемой https.
//
// # Не проверено на живом сайте (нет авторизованных запросов)
//
// Сверено по реальной разметке только анонимно: data-app-data главной страницы (csrf-token, userId=0 у гостя),
// профиль /users/{id}/ (offer-list-title-container, tc-item, tc-price[data-s], auto-dlv-icon), страница
// /lots/{node}/ (data-game). Всё остальное восстановлено по FunPayAPI и фикстурам в testdata/ (данные выдуманы):
// формат ответов /runner/ и /chat/history, форма offerEdit, ответы offerSave и lots/raise, баланс
// (.badge-balance), индикатор неактивного лота (класс warning), поведение MarkChatRead, текст ошибок.
//
// Самые хрупкие места (при смене вёрстки ломаются первыми):
//  1. Init: .user-link-name + data-app-data; по ним определяется авторизация.
//  2. Разбор списка чатов: a.contact-item, data-node-msg, .contact-item-message (на нём держится Poll).
//  3. Разбор сообщений: .chat-msg-text / .message-text, .media-user-name a.
//  4. Форма лота: form.form-offer-editor и правило пропуска скрытых select.
//  5. Профиль: .offer-list-title-container + a.tc-item, признак Active (класс warning).
//  6. Определение капчи по подстроке "captcha" в теле 401/403.
package funpay
