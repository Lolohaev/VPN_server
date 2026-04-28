# VLESS + Reality personal tunnel

Go-сервис поднимает `xray-core` внутри процесса, читает конфиг из JSON-файла, даёт API на Gin для hot add/remove пользователей и раз в сутки может ротировать `short_id` или `private_key`, после чего отправляет новые клиентские конфиги в Telegram. CLI построен на `cobra`.

Дополнительно сервис теперь умеет:

- собирать стандартные VLESS share links;
- генерировать QR-код как PNG через `github.com/skip2/go-qrcode`;
- принимать команды через Telegram-бота;
- опрашивать встроенный `StatsService` Xray и отправлять текстовый график трафика.

## Smart Routing

Сервис теперь поддерживает серверную "умную" маршрутизацию:

- зарубежные ресурсы по умолчанию идут в `freedom`;
- российские домены и `geoip:ru` режутся в `block`;
- отдельные зарубежные домены вроде `google.com`, `youtube.com`, `discord.com` можно явно держать в allow-list.

Это настраивается через `server.smart_routing` в конфиге.

Важно: это именно серверный split tunneling. Пока VPN включён, российские ресурсы не откроются "в обход VPN" на вашем устройстве — они будут заблокированы на сервере. Если нужна схема "зарубежное через VPN, российское напрямую с устройства", это уже клиентский split tunneling, его нужно настраивать отдельно.

## Geodata Auto Update

Сервис теперь сам:

- проверяет наличие `geoip.dat` и `geosite.dat` в `geodata.asset_dir`;
- скачивает их при первом запуске, если файлов нет;
- обновляет их по таймеру `geodata.update_hours`;
- после обновления перезапускает внутренний Xray instance, чтобы новые правила применились.

По умолчанию используются официальные release-asset URL Xray:

- `https://github.com/XTLS/Xray-core/releases/latest/download/geoip.dat`
- `https://github.com/XTLS/Xray-core/releases/latest/download/geosite.dat`

Папка с asset-файлами автоматически прокидывается в Xray через `xray.location.asset`.

## Health Check

Сервис также умеет выполнять периодическую внешнюю проверку через сам поднятый Xray instance:

- раз в `health_check.interval_minutes`;
- по `health_check.probe_url`;
- с таймаутом `health_check.timeout_sec`.

Если probe не проходит, сервис вызывает внутренний restart Xray:

1. `instance.Close()`
2. новый `instance.Start()`

Технически проверка делается через `core.Dial` внутри `xray-core`, то есть запрос идёт через сам активный instance и его маршрутизацию.

## Быстрый старт

1. Скопируйте [config.example.json](/Users/ruslan/GolandProjects/VPN_server/config.example.json) в `config.json`.
2. Заполните `server.domain`, `server.reality.dest`, `server.reality.server_names`, `api.auth_token`, Telegram-поля и список пользователей.
3. При необходимости отредактируйте `server.smart_routing.allow_domains` и `server.smart_routing.block_domain_suffixes`.
4. Оставьте `server.reality.private_key` и `server.reality.short_ids` пустыми, если хотите, чтобы приложение сгенерировало их автоматически при первом запуске.
5. Запустите сервис:

```bash
go run . --config config.json
```

Если используете порт `443`, на VPS обычно нужен запуск от root или через capability/port redirect.

## CLI flags

```bash
go run . --help
go run . --version
go run . --config config.json
go run . --check --config config.json
go run . --verbose --config config.json
```

- `-c, --config`: путь к конфигу приложения
- `--check`: только валидирует конфиг и завершает работу
- `-v, --verbose`: включает более подробные стартовые логи и поднимает `xray` log level до `info`
- `--help`, `--version`: стандартные флаги Cobra

## API

Все защищённые эндпоинты требуют заголовок:

```text
Authorization: Bearer <api.auth_token>
```

- `GET /health`
- `GET /users`
- `POST /users`
- `DELETE /users/:email`
- `GET /client-configs`
- `GET /share-links`
- `GET /stats`
- `GET /server`
- `POST /rotate`
- `POST /rotate/short-id`
- `POST /server-name`

## Geo Data

Для правила `geoip:ru` и `geosite:category-ru` Xray требует актуальные `geoip.dat` и `geosite.dat`. Теперь сервис сам проверяет их наличие и обновляет их автоматически, но при проблемах с GitHub или сетью Xray всё равно сможет использовать явные `domain:` и `regexp:` правила из `server.smart_routing`.

Пример добавления пользователя:

```bash
curl -X POST http://127.0.0.1:8080/users \
  -H 'Authorization: Bearer replace-with-long-random-token' \
  -H 'Content-Type: application/json' \
  -d '{"email":"laptop","uuid":"22222222-2222-2222-2222-222222222222","flow":"xtls-rprx-vision"}'
```

## Что делает ротация

- `rotation.strategy = "short_id"`: меняет только `short_id`, серверный private key остаётся прежним.
- `rotation.strategy = "private_key"`: меняет `private_key`, вместе с ним меняется и клиентский `public_key`.

В обоих случаях приложение:

1. обновляет `config.json`;
2. пересобирает внутренний Xray-инстанс;
3. отправляет новые VLESS-ссылки в Telegram.

## Telegram команды

Бот поддерживает две роли:

- админы: `telegram.admin_chat_ids`
- клиенты: `users[].telegram_chat_id`

Админы получают общую рассылку со всеми share links и имеют доступ ко всем командам.
Клиенты считаются привязанными к своему VPN-пользователю и получают только свой конфиг/QR.

- `/help`
- `/links`
- `/qr`
- `/qr <email>`
- `/stats`
- `/health`
- `/rotate_shortid`
- `/set_server_name <name>`
- `/server`

`/qr` отправляет PNG с QR-кодом для share link выбранного пользователя.

`/stats` отправляет сводку по пользователям, online-статус и текстовый sparkline-график по последним сохранённым сэмплам.

`/health` вручную запускает probe через текущий Xray instance и показывает результат.

Ограничения доступа:

- админ может использовать все команды;
- клиент может использовать `/help`, `/links`, `/qr`, `/server`;
- клиент через `/links` и `/qr` получает только свой собственный конфиг.

## Замечание по статистике

Хотя в сообщении упомянут `sing-box`, текущий сервис построен на `xray-core`, поэтому статистика берётся из встроенного `Xray StatsService`, который уже включён в конфиг и опрашивается из Go-кода.
