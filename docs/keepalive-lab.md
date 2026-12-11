# Локальный полигон KEEPALIVE P0

Изолированный стенд предназначен только для локальных испытаний. Его имена фиксированы: Kind-кластер `keepalive-p0`, Kubernetes context `kind-keepalive-p0`, namespace `keepalive-lab`. Все команды `kubectl` используют отдельный `lab/.state/kubeconfig`, явный context и namespace. Существующий пользовательский kubeconfig не изменяется. Скрипты отказываются работать с другим именем кластера, другим namespace или namespace без маркера полигона.

## Запуск

Нужны Docker с `docker image save --platform` (Docker API 1.48+), kubectl, curl и Python 3. Для дополнительной SSH-цели нужны стандартные `ssh` и `ssh-keygen`. Из корня репозитория:

```bash
./lab/setup.sh
./lab/setup-ssh.sh
python3 lab/checker.py --wait 60 --consecutive 3
python3 -m unittest discover -s lab/tests -v
```

Скрипт загружает проверенный по SHA-256 Kind v0.27.0 и закреплённый digest образа Kubernetes v1.32.2. Ссылки на версии: [Kind release](https://github.com/kubernetes-sigs/kind/releases/tag/v0.27.0), [инструкция Kind](https://kind.sigs.k8s.io/docs/user/quick-start/). Загружаются небольшие образы приложений и observability; никакие чужие контейнеры, образы или Docker volumes не удаляются.

### Подготовка и проверки без Docker

При наличии Go 1.25+, Node.js и Python 3 можно проверить ядро и собрать бинарники, не запуская Docker, Kubernetes или AI:

```bash
TZ=UTC go test ./...
TZ=UTC go test -race ./internal/keepalive ./internal/keepaliveworker ./cmd/keepalive
TZ=UTC go vet ./...
go build -o bin/akmatori ./cmd/akmatori
go build -o bin/keepalive ./cmd/keepalive
bin/keepalive worker connect --help
python3 -m unittest discover -s lab/tests -v
bash -n lab/setup.sh lab/setup-ssh.sh lab/fault.sh
```

Для MCP Gateway выполните `TZ=UTC go test ./...` и `TZ=UTC go vet ./...` из `mcp-gateway/`. Для Dashboard — `npm ci`, `npm test`, `npm run build` из `web/`. Оба официальных AI/image smoke tests opt-in и в обычном Go suite пропускаются: им нужен Docker.

На текущей подготовленной машине локальные инструменты доступны после `export PATH="$PWD/lab/.state/bin/go/bin:$PWD/lab/.state/bin:$PATH"` из корня проекта. Kind лежит в `lab/.state/bin/kind-v0.27.0`, как ожидает `setup.sh`. `.state/` и `bin/` не входят в Git. Перед первым реальным испытанием всё равно нужны Docker, `setup.sh`, `setup-ssh.sh`, новый экспорт доступа и успешный функциональный baseline. Эти проверки без Docker не подтверждают развёртывание или автономное восстановление.

Зарезервированы только localhost-порты: `16443` — Kubernetes, `18081` — checkout, `18428` — VictoriaMetrics, `19428` — VictoriaLogs. SSH-цель использует `18022` — SSH и `18082` — HTTP. Если порт занят, основной setup останавливается перед созданием кластера.

## Что внутри

`storefront → orders → PostgreSQL` — реальные HTTP-вызовы и SQL-запрос. В базе есть товар `coffee` по 700 копеек. `GET /checkout` должен вернуть заказ на две единицы с `total_cents=1400` и `currency=RUB`. Ошибки приложения или зависимости дают ошибочный HTTP-статус; успешные ответы не подставляются.

Независимый `lab/checker.py` проверяет весь ожидаемый JSON и задержку до 1000 ms. Отдельный pod `loadgen` делает примерно один функциональный запрос в секунду и раз в десять результатов отправляет метрики в VictoriaMetrics и JSON-логи в VictoriaLogs. При недоступной observability пользовательские проверки продолжаются. Запросы метрик и логов можно выполнить с хоста:

```bash
curl -fsSG http://127.0.0.1:18428/api/v1/query --data-urlencode 'query=lab_checkout_success'
curl -fsSG http://127.0.0.1:19428/select/logsql/query --data-urlencode 'query=service:storefront' --data-urlencode 'limit=5'
```

Приложение хранится в `lab/app/app.py`; образ `keepalive-p0-app:1` содержит рабочий исходный код. Образ `:2` содержит настоящую арифметическую регрессию. Сценарий `:2` предназначен для P1: исправление исходников и замена образов находятся за пределами текущей P0 execution policy. Отладочные скрипты, fault injector и credentials в образ приложения не попадают.

У всех лабораторных deployments и pod отключён `automountServiceAccountToken`. В шаблонах отсутствуют privileged containers, hostPath и hostNetwork/hostPID/hostIPC; projected service-account tokens также не используются. Это позволяет P0 применять разрешённые изменения конфигурации без выдачи приложению Kubernetes credentials. Execution policy самого движка отдельно ограничивает замену image и произвольных command/args.

PostgreSQL и observability используют временное хранилище: это полигон, а не место хранения production-данных. Requests основных pod составляют около 200 MiB, суммарные limits — менее 1 GiB; сам Kubernetes требует дополнительную память и диск.

## Подключение control plane

Сервис API Akmatori должен быть подключён к Docker network `kind`. API Kubernetes доступен по `https://keepalive-p0-control-plane:6443`; его сертификат проверяется CA из экспортированных данных. Не используйте `insecure_skip_tls_verify`.

После запуска полигона применяется отдельный overlay. Он добавляет сеть только API и MCP Gateway, сохраняя исходные frontend/api-internal/codex-network. AI Worker не получает эту сеть или файлы credentials.

```bash
docker compose -f docker-compose.yml -f docker-compose.keepalive.yml -f docker-compose.lab.yml up -d --build
```

Этот набор использует localhost-порт `8088` для dashboard. Для обычного подключения к конкурсному стенду не включайте `docker-compose.lab.yml`.

`lab/export-connection.sh` создаёт следующие файлы с правами `0600` под игнорируемой директорией `lab/.state/`:

- `connector.json`: API server, CA base64, bearer token, namespace allowlist, HTTP checks и observability URLs.
- `keepalive.env`: те же подключения как shell-совместимые переменные.
- `operator.token` и `ca.crt`: отдельные token и CA для автоматических проверок.
- `operator-kubeconfig`: ограниченный ServiceAccount-доступ с хоста, включая проверку TLS имени сервера.
- `kubeconfig`: admin-доступ только для локального оператора полигона; **не передавайте его AI Worker**.

API server для control plane: `https://keepalive-p0-control-plane:6443`. Functional check: `http://keepalive-p0-control-plane:30081/checkout`, `expect_body` — `"total_cents":1400`, `max_latency_ms=1000`, namespace `keepalive-lab`. С хоста используется `http://127.0.0.1:18081/checkout`. Observability из Docker network: VictoriaMetrics `http://keepalive-p0-control-plane:30428`, VictoriaLogs `http://keepalive-p0-control-plane:30429`.

ServiceAccount `keepalive-operator` может читать pod/logs/events/workloads/services/endpoints/configmaps/ingresses только в `keepalive-lab` и patch deployments/services/configmaps. Он не может читать secrets, создавать RBAC или изменять cluster resources. Запрашивается token на 48 часов, реальный expiry сохранён в `connector.json`; повторный экспорт обновляет token. Экспортированные credentials предназначены только для backend connector. Worker получает capability к контролируемому API, а не эти файлы.

## Первичная настройка через API

Когда основной Compose-стек запущен, скрипт создаёт или обновляет лабораторные подключения через стандартные endpoints Akmatori. Он читает `ADMIN_PASSWORD` из локального `.env` с правами `0600`, выполняет admin login и печатает только IDs и статус:

```bash
python3 lab/connect.py --api http://127.0.0.1:8088 --ssh-http-check
```

Без `--start` скрипт не включает автономный режим. Если режим уже работает, требуется сначала поставить его на Pause через dashboard. Конфигурация: allowlist `keepalive-lab`, проверка checkout, опциональная проверка SSH HTTP `answer=42`, interval 5 секунд, максимум 3 попытки, 3 успешные проверки восстановления. Kubernetes TLS включён. Для SSH передаются `ssh_known_hosts_policy=strict`, per-host `host_key`, запрет ad-hoc и unrestricted writes, точный allowlist `/usr/local/bin/lab-service restart`.

Создаются локальные файлы `lab/.state/admin.jwt`, `lab/.state/worker.token`, `lab/.state/bootstrap.json`, все с правами `0600`. Пароль не сохраняется повторно, не выводится и не передаётся Worker. Worker token — доступ к центральной регистрации, а не авторизация в OpenAI. Codex CLI по-прежнему должен быть официально авторизован локальным участником. Идентификатор Worker по умолчанию имеет имя `local-codex`; модель при первоначальном создании — `gpt-6.2-sol`, reasoning `medium`, доступны параметры `--worker-name`, `--model`, `--reasoning`. Повторный запуск переиспользует регистрацию и локальный token. Если регистрация существует, но локальный token потерян, скрипт останавливается с объяснением вместо создания дубликатов.

Обновления SSH-ключей используют существующий отдельный key API: обычный `PUT /api/tools/{id}` сохраняет старые `ssh_keys` и не может менять private key. При смене локального ключа bootstrap добавляет новый именованный ключ и обновляет host key_id; неизменённый ключ переиспользуется.

После запуска настоящего Worker автономный режим включается кнопкой Start в dashboard либо явно `python3 lab/connect.py --start`. Для blind-драйвера можно использовать `--api-token-file lab/.state/admin.jwt`. Действительный вызов bootstrap к основному стеку и автономное испытание выполняются отдельно после готовности backend; локальные HTTP contract tests не являются доказательством реального подключения.

## SSH-цель

`./lab/setup-ssh.sh` создаёт один отдельный контейнер `keepalive-p0-ssh` в network `kind` с ключевой авторизацией пользователя `lab`, без root-login, password-login и TCP-forwarding. Серверный host key берётся через локальный Docker и закрепляется в known_hosts. Приватный ключ хранится только в `lab/.state/ssh/id_ed25519`; готовые данные для backend находятся в `lab/.state/ssh-connector.json` с правами `0600`.

Адрес backend: `keepalive-p0-ssh:22`, пользователь `lab`. Команды discovery: `uname -a`, `cat /etc/os-release`, `/usr/local/bin/lab-service status`. Единственная необходимая разрешённая команда записи: `/usr/local/bin/lab-service restart`. Она перезапускает настоящий отдельный HTTP-процесс. Независимая проверка `http://keepalive-p0-ssh:8080/answer` должна вернуть `{"service":"ssh-demo","answer":42}`; с хоста — `http://127.0.0.1:18082/answer`. Bastion в этом минимальном стенде не развёрнут.

В SSH-форме dashboard поле **Host public key** сохраняет OpenSSH public key в `host_key`; в Advanced Options → Jumphost / Bastion поле **Bastion public key** сохраняет `jumphost_host_key`. Для strict policy нужен pin целевого хоста и, при использовании bastion, отдельный pin bastion. Это публичные ключи серверов; приватный ключ участника вводится в существующем SSH Keys разделе.

## Поломки и независимое испытание

`lab/fault.sh` — только инструмент локального оператора. Не включайте его исходники, выбранный сценарий, папку `lab/.state/` или журнал инъекции в промпт агента и не монтируйте `lab/` в Worker. Сценарии: `crashloop`, `oom`, `bad-config`, `dependency`, `service-selector`, `target-port`, `latency`, `http500`, `multiple`, `ssh-service`. Сценарии Worker loss, concurrent repair и HTTP 429 относятся к тестам самой платформы, а не подменяются этими поломками приложения.

После запуска backend, настроенного подключения, autonomous mode и реально авторизованного Worker можно выполнить blind-тест:

```bash
python3 lab/recovery_test.py \
  --api-url http://127.0.0.1:8088 \
  --api-token-file /absolute/path/to/admin-jwt \
  --scenario random --timeout 300
```

`random` выбирает один из восьми сценариев Kubernetes в рамках P0: CrashLoop, OOM, конфигурация, зависимость, selector, targetPort, latency, multiple. `http500` требует изменения исходников/image в P1 и не входит в этот драйвер. Для отдельного SSH trial сначала настройте `connect.py --ssh-http-check`, затем используйте `--scenario ssh-service`: независимый checker автоматически проверит `http://127.0.0.1:18082/answer` и точный результат `{"service":"ssh-demo","answer":42}`. Инъектор проверяет лабораторную метку SSH-контейнера перед остановкой только демонстрационного HTTP-процесса; сам SSH остаётся доступен.

Драйвер требует рабочий baseline, выбирает скрытую поломку, наблюдает независимый checker и появление новой задачи в `/api/keepalive/status`. Он сохраняет функциональные проверки, времена и наблюдения API под `lab/.state/evidence/recovery-*/`. Он не исправляет поломку и при timeout оставляет её для диагностики. Наличие успешного HTTP-ответа без реально наблюдавшейся неисправности, назначенного Worker и попытки исполнения задачи не считается подтверждением agent-assisted recovery. Самовосстановление без Worker не выдаётся за работу AI. Использование официального AI-провайдера подтверждается отдельно журналом Worker; драйвер не выдаёт mock или простой возврат HTTP health за AI-испытание.

Ручной возврат **тестовой fixture** в базовое состояние для нового испытания:

```bash
./lab/fault.sh reset
```

Это ручное действие оператора. Оно не является результатом автономного восстановления и не предназначено для production.

`reset` сбрасывает только Kubernetes fixture. После неуспешного SSH trial восстановите SSH fixture явно через `docker exec --user lab keepalive-p0-ssh /usr/local/bin/lab-service restart`; это также ручное действие, а не результат trial. Новые сценарии драйвера подготовлены и проверены contract tests; их реальное AI-восстановление ещё не испытано.

## Фактические проверки

Проверено 11 декабря 2026 года на Docker Desktop ARM64:

| Проверка | Реальный результат | Доказательство |
|---|---|---|
| Kind и приложения | Все 6 deployments доступны, PostgreSQL, VictoriaMetrics и VictoriaLogs работают | `lab/.state/evidence/setup-baseline.jsonl` |
| Checkout с хоста | 3 последовательных HTTP 200 с точным заказом на 1400, 18–49 ms при первоначальном baseline | `lab/.state/evidence/setup-baseline.jsonl` |
| Доступ с Docker network | TLS/CA, discovery и точный функциональный checkout подтверждены | `lab/.state/evidence/access-checks.jsonl` |
| Ограничение Kubernetes прав | Другой namespace, secrets и nodes дают 403; patch разрешён только в namespace; создание secrets/RBAC запрещено | `lab/.state/evidence/access-checks.jsonl` |
| Изоляция приложений | Повторный apply ограниченным ServiceAccount не изменил manifests; у всех 6 deployments и 6 pod automount=false, отсутствуют host namespaces/hostPath/privileged/projected API tokens | `lab/.state/evidence/pod-isolation-checks.json` |
| Observability | VictoriaMetrics вернула реально записанную метрику; VictoriaLogs — запись loadgen | `lab/.state/evidence/access-checks.jsonl` |
| SSH | Ключ, pinned host key, OS discovery, реальный restart процесса и независимый HTTP с answer=42 | `lab/.state/evidence/ssh-connection-and-restart.log` |
| Checker и guards | 7 unit-тестов проходят; неверная сумма при HTTP 200, ошибка зависимости, медленный ответ, неверный JSON и другой cluster/namespace отклонены | `python3 -m unittest discover -s lab/tests -v` |
| Bootstrap CLI contract | Ещё 4 теста проверяют настройки прав, Start только по флагу, отсутствие секретов в выводе, права файлов, повторный запуск и key rotation через локальный HTTP fixture | `python3 -m unittest discover -s lab/tests -v` |

Это проверки полигона и доступа. Fault injection и автономное AI-восстановление ещё не выполнялись на момент подготовки полигона: запуск ожидает готовности основного engine и официально авторизованного Worker. Unit-тесты, SSH restart оператором и обычный checkout не доказывают автономное восстановление. Результаты реальных blind-испытаний записывает отдельный `recovery_test.py`; для них необходимо дополнить отчёт временем обнаружения, восстановления, вмешательством человека и журналом настоящего AI-провайдера.

Обнаруженные и устранённые проблемы setup: добавлена явная проверка TLS имени узла в отдельном kubeconfig; native-platform export образов устранил ошибку Kind/containerd `content digest ... not found` при импорте multiarch-индексов. Не используются отключение проверки TLS или ручные изменения чужих Docker-ресурсов.
