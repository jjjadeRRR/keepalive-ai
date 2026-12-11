# KEEPALIVE — статус текущего этапа

Дата checkpoint: 12 декабря 2026 года. По запросу владельца завершается текущая задача, ai-memory и публикация исходников; весь раздел P0 не объявляется завершённым.

## Продолжение без Docker — 12 декабря 2026 года

Контекст восстановлен через `ai-memory-handoff`, ai-memory, Git и этот отчёт. В памяти новой копии репозитория оказался только краткий handoff; подробные результаты предыдущего этапа подтверждаются сохранённым checkpoint ниже. Пользователь явно попросил пока работать без Docker и оформить результат отдельным pull request.

Текущая машина — Linux x86_64. Здесь нет прежнего Kind, runtime volumes, `.env`, инфраструктурных credentials и сырых доказательств прошлых испытаний. Docker не запущен; Kubernetes и SSH-полигон в этой сессии **не разворачивались**, новых AI-recovery результатов нет. Исторический раздел о работающем стенде ниже не описывает состояние этой машины.

Подготовлены проверенные по SHA-256 локальные инструменты в git-ignored `lab/.state/bin/`: Go 1.25.14 (`go/bin/go`), kubectl 1.32.2, Kind 0.27.0 (`kind-v0.27.0`). Собраны `bin/akmatori` и `bin/keepalive`. Официальный установленный Codex CLI 0.177.1 сообщает `Logged in using ChatGPT`; это проверка локальной авторизации, не AI-восстановление. Credentials не копировались в проект.

Исправлена подтверждённая регрессионным тестом гонка SSH: hostname и IP одного хоста позволяли двум задачам обходить блокировку. Теперь P0 сериализует записи на весь SSH connector до независимой verification. Сохраняется защита незавершённых per-host locks старой версии, включая предыдущую lease той же задачи. Это консервативная блокировка: разные хосты одного коннектора также изменяются последовательно.

Blind-драйвер дополнен сценариями `oom`, `dependency`, `multiple`, `ssh-service`; SSH проверяется точным JSON с `answer=42`. Задача, закрытая без назначенного Worker и попытки исполнения, больше не считается подтверждением agent-assisted recovery. `provider_verified` по-прежнему требует отдельного доказательства официального AI-клиента. Добавлены CI-проверки P0 с race detector и Python contract tests без Docker.

Проверки этой сессии: полные Go suites API и MCP Gateway в UTC, `go vet` обоих модулей, P0 `-race`, 305 frontend tests, production build frontend, 14 lab contract tests, shell syntax checks. Это локальные/component проверки, не замена оставшейся fault matrix. Конкретный результат CI опубликован в pull request.

Дальше, когда Docker снова разрешён: [запуск полигона](keepalive-lab.md), выпуск новых локальных credentials, Compose build, `connect.py --ssh-http-check`, подключение настоящего Worker, Start и оставшиеся blind trials. Начать с SSH и OOM/dependency; отдельно проверить Worker loss, rollback, конфликты и 429. Не переносить старые токены и не считать первоначальное состояние исправным без checker.

## Предыдущий Docker checkpoint: фактически работавшая система

Akmatori из upstream commit `6090bc824df876b4d6dec8743e384e0f40b9b64f`: существующие Dashboard, REST API, incident/agent-run tables, PostgreSQL и MCP Gateway. В API добавлен `internal/keepalive`; отдельный официальный Codex Worker — `cmd/keepalive`, `internal/keepaliveworker`. Второго frontend/backend и дополнительной БД нет.

Система развёрнута через Compose. Локальный Kind `keepalive-p0`, namespace `keepalive-lab`: storefront → orders → PostgreSQL, VictoriaMetrics, VictoriaLogs и реальная нагрузка 1 request/sec. Отдельная SSH-цель проверена по pinned host key. Все поломки выполнялись только здесь; чужие Docker-сервисы и конкурсная инфраструктура не изменялись.

## Реальные испытания восстановления

| Сценарий | Обнаружение / восстановление | Агент и результат | Участие человека |
|---|---|---|---|
| Неверный Kubernetes Service targetPort | Первый инцидент обнаружен за 5,824 с; начальный прогон не восстановился. После исправления платформы изменён только targetPort `8099 → 8080`, checkout восстановлен, сервер подтвердил 3 последовательные проверки | Реальный официальный Codex CLI 0.177.1, ChatGPT, `gpt-6.2-sol`, MCP repair; task 1 resolved | Исправлялась платформа и повторно выдавалась задача. Инфраструктурное исправление выполнил агент. Этот прогон не используется как показатель быстрого MTTR |
| Новый CrashLoopBackOff после чистого baseline | Создание инцидента: **6,746 с**; независимое функциональное восстановление: **53,100 с**; независимое серверное закрытие: **86,537 с** | Тот же реальный Codex, task 2, одна попытка. Агент исследовал фактические данные и исправил env deployment/orders через MCP | После injection ручного ремонта и подсказки причины не было |

HTTP checker проверяет реальный checkout и итог `total_cents=1400`. Успешная команда сама по себе не закрывает инцидент: проверяются свежие функциональные ответы, Pod readiness и rollout, три раза подряд. Код injector и выбранный сценарий не монтируются в Worker и не передаются в AI prompt.

Сырые локальные доказательства намеренно исключены из Git: `lab/.state/evidence/recovery-20261211T120811Z`, `recovery-20261211T162627Z`, `core-baseline.json`, browser/access checks. Драйвер помечает `provider_verified=false`, потому что HTTP health сам по себе не доказывает AI; настоящий провайдер отдельно проверен официальными CLI/image/MCP probes и наблюдавшимся запуском Worker. Здесь нет подмены AI детерминированным repair worker.

## Проверки компонентов

- Go backend и Worker: behavioral/race tests для lease expiry, cancellation, bounded manual retry, конфликтов, namespace/patch boundaries, independent verification, rollback preconditions, protected resources, redaction и timeline.
- RequestGuard: настоящий локальный HTTP 429 с Retry-After, cache/singleflight, Watch starvation и bounded waiting. Это component tests, не отдельные конкурсные AI-инциденты.
- SSH: реальный OpenSSH, правильный/неправильный pinned host key, bastion tests; операторский process restart и независимый HTTP `answer=42`.
- Scoped RBAC/TLS/network: 11 реальных checks; другой namespace, secrets, nodes/RBAC writes отклоняются.
- Browser: authentication/navigation, сохранение черновика при polling, Test connections, incident/activity links, desktop и 390×844, console без ошибок. Старые инциденты до исправления аудита имеют пустой Timeline; новые действия записываются также в существующий agent run.
- Frontend: 305 tests, build и targeted ESLint; lab: 11 tests. Upstream agent-worker: 517 tests и build прошли при повторном полном запуске; первый прогон дал flaky WebSocket `Unexpected server response: 200` в `orchestrator.test.ts / should map thinking_level to thinking_level` без изменений этого пакета. Полные Go suites запускаются в UTC, как Docker/CI. Без UTC у upstream воспроизводились SQLite time-range failures `TestHandleEvents_Filters/time_range`, gateway `TestSearch_Filters` и `TestList_TimeRangeFilter`; они не скрываются как успешные default-timezone tests.

## Исправленные при реальном запуске проблемы

1. В Node slim Worker отсутствовал системный CA store, используемый Rust-клиентом Codex: `workspace routing discovery failed`. Установлены `ca-certificates`, отключён ненужный встроенный apps MCP; реальный AI preflight прошёл.
2. `approval_policy=never` не разрешает MCP автоматически. Двум конкретным инструментам заданы официальные `approval_mode="approve"`; native read-only policy и запрет чтения auth/proc сохранены. Реальный harmless MCP fixture вызвал observe и repair.
3. Rate-limit waiting ошибочно учитывалось как latency; теперь измеряется HTTP transport. Watch имеет отдельные слоты и не блокирует диагностику/lease maintenance.
4. Отмена/исчерпание попыток могли блокировать продолжение. Есть ограниченный явный Retry task с историей; старые capabilities отзываются.
5. У upstream SSH policy `strict` фактически не проверяла host keys. Исправлены target/bastion callbacks; pins вводятся в существующей форме.
6. Исправлены закрытие incident field, lease cleanup, timeline, API abort outage и неполные guardrails Kubernetes.

## Ограничения и незавершённый P0

- Полная обязательная matrix из AGENTS.md ещё не пройдена: OOM, dependency outage, несколько сбоев, latency, Worker loss, неудачный ремонт/rollback, конфликт агентов и 429 не все испытаны как реальные end-to-end AI-сценарии. Наличие unit/component tests не заменяет эти испытания.
- Автономное SSH-восстановление в полном loop пока не подтверждено; подтверждены соединение, строгая идентификация и execution primitives.
- Discovery и monitoring покрывают выбранные namespaces/SSH/HTTP. VictoriaMetrics/VictoriaLogs на полигоне работают и проверены напрямую; их непрерывная интеграция в engine пока не реализована. Grafana/Git/skills/runbooks/memory/webhooks остаются upstream-возможностями, не сертифицированными этим этапом.
- P0 использует один Kubernetes и один SSH connector. Kubernetes вводится через API credentials/CA; импорт произвольного kubeconfig, exec-auth и полноценная проверка VPN-топологии не реализованы.
- Не реализованы P1 team orchestration/Antigravity/escalation/source-code fixes и P2 proactive/runbook learning.
- Kubernetes execution намеренно узкий: env/resources/replicas и Service selectors/ports; env/reset command требуют workload без ambient service-account/host authority. Нет произвольного image/command/script/ConfigMap write. Содержимое ConfigMaps скрыто; baseline не восстанавливается вслепую.
- Rollback имеет тестированный минимальный journal и concurrency guards, но регрессивный AI-ремонт на настоящем Kind ещё не проверен. Неизвестный исход удалённой операции требует осмотра состояния; Emergency Stop не обещает остановить уже принятую удалённую команду.
- Codex auth остаётся локальной. Обновления авторизации внутри ephemeral container не записываются назад; при истечении исходного login требуется локальная авторизация. Квоты, доступность моделей и usage не выдумываются.
- Credentials используют существующее хранилище Akmatori; новые Workers не получают инфраструктурные credentials. Полный аудит и шифрование at-rest не входили в завершённый этап.

## Состояние стенда на предыдущей машине

После испытаний autonomous mode переведён в Pause, тестовый Codex Worker остановлен. Compose и Kind оставлены работающими, мониторинг сохраняется; новые AI-вызовы и автоматические изменения до Start/подключения Worker не выполняются. Локальные credentials остаются в git-ignored `.env` и `lab/.state/`.

## Продолжение

Начинать с актуального scope пользователя, ai-memory и этого отчёта. Не считать P0 завершённым, не добавлять P1/P2 автоматически. При разрешении продолжать — сначала оставшиеся реальные fault trials и устранение обнаруженных недостатков. Повторять deployment/recovery строго на локальном Kind или явно выделенном команде стенде.
