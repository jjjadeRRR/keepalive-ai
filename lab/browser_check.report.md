# Проверка браузера KEEPALIVE P0 — 12 декабря 2026

Проверен реально запущенный `http://127.0.0.1:8088/keepalive` через Playwright CLI, с авторизацией из приватного локального JWT. Поломка targetPort уже существовала до проверки. Engine оставался в `paused`, задача №1 — в `blocked`, с 3 использованными попытками. Start, Save configuration, отмена/повтор задачи, создание токенов, fault injection и вызовы AI в этой проверке не выполнялись.

| Сценарий | Наблюдение |
|---|---|
| Авторизация и навигация | Открылся dashboard пользователя admin; onboarding закрыт кнопкой Skip for now. |
| Несохранённая конфигурация | Значение polling interval изменено кликом/fill с 5 на 17. После реального обновления polling осталось 17; серверная конфигурация осталась 5. Start и Test connections отключены, показано Unsaved changes. Reload отбросил черновик. |
| Test connections | Кнопка вызвала только POST `/api/keepalive/test`, без автоматического сохранения. Показаны доступные Kubernetes list/watch/patch и 6 pod, SSH reachable, исправный ssh-answer; checkout корректно отмечен unhealthy с upstream backoff. |
| Инцидент | Ссылка открыла существующий UUID `8755c1a1-5053-47fc-b4b8-b18f4daa3d75`. Отображаются 3 Runs и No progress; Timeline пуст. История расследования доступна отдельно в KEEPALIVE Activity. |
| Activity | Видны detected, assigned, agent_completed и сообщения official CLI exit 1. Ссылка Task #1 переводит на `/keepalive#task-1`. |
| Мобильный экран | При 390×844 ширина документа и main равна 390. Start, Pause и Emergency Stop целиком видны; Emergency Stop переносится на следующую строку. Таблицы используют собственную горизонтальную прокрутку. |
| Console | На проверенных страницах Playwright не обнаружил console errors. |

Снимки `desktop-overview.png`, `dirty-config.png`, `incident-page.png`, `mobile-overview.png`, `connection-results.png` сохранены под `lab/.state/evidence/browser/` и открыты для визуальной проверки. Токены на снимках отсутствуют. Там же находятся snapshots, `poll-check.txt`, `mobile-geometry.txt`, `request-summary.txt`, `console-errors.txt` и финальное состояние. Временный файл авторизации после загрузки в браузер удалён.

Исправлена отдельная ошибка `fetchApi`: AbortError при размонтировании компонента больше не превращается в ApiError(0) и глобальное ложное сообщение API unavailable. Сначала воспроизведено падение нового теста; затем добавлена проверка отмены перед обработкой сетевой ошибки. Настоящие сетевые ошибки по-прежнему переключают availability в false.

Проверки исходного кода: 2 новых теста `client.abort.test.ts` прошли; полный `npm test` — 32 файла, 301 тест; `npm run build` и eslint для двух изменённых файлов завершились с кодом 0. Production build сообщил существующее предупреждение о размере JS chunk, eslint — устаревшие данные baseline-browser-mapping. Сборка исходников не заменяет обслуживаемый Docker image: для исправления AbortError в запущенной странице нужен rebuild/redeploy frontend.

Это проверка интерфейса и обработки отмены запроса. Она не доказывает автономного восстановления: существующая неисправность и blocked-задача сохранены для дальнейшей диагностики официального Worker.
