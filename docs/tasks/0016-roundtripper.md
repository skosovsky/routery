---
id: 0016
title: "Добавить обратный HTTP adapter с корректным ownership"
status: done
priority: medium
created: 2026-12-22
---

# Добавить обратный HTTP adapter с корректным ownership

## Зачем

> Статус: DONE / PASS. A/B APPROVE на одном final code SHA; v0.7.2 опубликован и подтверждён remote refs, CI и consumer regression на скачанных модулях. Фактические результаты — в разделе ниже.
>
> **Основание:** RTR SDK candidate — конкретный пробел ext/http, проверено на v0.7.0.
>
> [Профильный отчёт] (внешний материал `ai-libs/reviews/kosmify-post-upgrade-2026-10-11/routery.md`) · [Общие результаты] (внешний материал `ai-libs/reviews/kosmify-post-upgrade-2026-10-11/README.md`). Пути к коду ниже относительны репозиторию, указанному в контексте.

## Что сделать

> ## Зависимости
>
> Нет. Сначала сверить замечание с актуальным исходным кодом и опубликованными модулями.
>
> ## Конкретное изменение
>
> В ext/http добавить минимальный adapter RouteHandler → net/http.RoundTripper. Использовать существующие request preparation/result lifetime контракты, без новой ownership модели. Зафиксировать status-error → HTTP response mapping и границы responsibility. Перед добавлением публичного API подтвердить второе применение того же узкого transport-контракта (существующим consumer либо отдельным net/http fixture), без нового продуктового wiring.
>
> Consumer: Kosmify internal/infrastructure/httpclient/telegram_routery.go — handlerRoundTripper, requestOwnedBody, routeOwnedBody. Переносится транспортная механика. Breaker, retry policy, Telegram/GenAI classification и business decisions остаются у приложения.
>
> ## Детализация реализации по текущему коду
>
> Baseline SDK `3edd60853de4e1eddfbe3ae4ff11458b5055b10b`; audit pin v0.7.0. В `ext/http/executor.go` уже есть `NewRouteHandler(*http.Client)`, `StatusError`, `PrepareRequest`, `ownedBody` и `Timeout`; reverse adapter отсутствует. `invoke.go:InvokeRouteHandler` проверяет context и вызывает `ValidateRouteResult`, который **не закрывает** lifetime при error. `lifetime.go:Lifetime.Close` уже exactly-once и сохраняет cleanup error — второй ownership framework не нужен.
>
> ### Предлагаемый API — ещё не существует
>
> Новый файл `ext/http/roundtripper.go`, package `routeryhttp`:
>
> ```go
> // Proposed: one invocation; retry/classification remains caller-owned.
> func NewRoundTripper(
>     handler routery.BasicRouteHandler[*http.Request, *http.Response],
> ) http.RoundTripper
> ```
>
> Constructor может возвращать transport, чей RoundTrip при nil handler возвращает wrapped `routery.ErrInvalidConfig`; не panic. Не добавлять автоматические retries, breaker, provider configuration или новый универсальный mapper.
>
> ### Точный алгоритм RoundTrip
>
> 1. Проверить nil request. Сохранить исходный context; сделать `req.Clone(req.Context())`, не менять исходные fields/headers. Если request Body ненулевой — заменить body **клона** на небольшой `sync.Once` wrapper, который хранит underlying Close error. Он нужен для shared close ownership leaf transport/error path; повторный Close возвращает ту же ошибку. Для nil body cleanup no-op.
> 2. Один вызов `routery.InvokeRouteHandler(ctx, cloned, handler)`. Ни чтения/buffering всего body, ни implicit `PrepareRequest`. Если выбранный handler требует replayable request, caller выполняет существующий `PrepareRequest` явно; документировать это на composition с `NewRouteHandler`. Простая цепочка leaf RoundTripper должна принимать streaming POST body без GetBody.
> 3. Success требует `HasPayload && Payload != nil`. Для обычной непустой response Body вернуть reader с exactly-once `Close`, который сначала закрывает canonical response owner (`result.Lifetime.Close()` при наличии lifetime, иначе исходный response.Body.Close()), затем входной request-body once-wrapper из шага 1; вернуть `errors.Join(responseCloseErr, requestCloseErr)` и сохранить этот результат для повторных Close. Не закрывать underlying response body дополнительно к lifetime. Это обязательный fallback ownership: `NewRouteHandler.cloneForAttempt` при `GetBody != nil` отправляет **новое** тело, поэтому leaf не закрывает входное; successful middleware short-circuit также может вообще не вызвать leaf. В обоих случаях входное body всё равно закроется при Close возвращённого ответа. Не закрывать request/response при выходе из RoundTrip на одних headers: upload и чтение response могут ещё продолжаться. Если leaf уже закрыл входное тело, once-wrapper предотвращает повторный underlying Close.
> 4. Success с nil response Body: если ContentLength > 0 и метод не HEAD, вернуть protocol/config error и закрыть abandoned lifetime. Для допустимого пустого body обеспечить ненулевой reader (`http.NoBody`), обёрнутый тем же combined Close из шага 3: даже без response lifetime нужно закрыть оставшийся request body. Не терять lifetime на HEAD/204/нулевой длине. Поле Response.Request не обязано быть pointer-equal исходному request.
> 5. Error/rejection/nil payload: вернуть `(nil, errors.Join(primaryErr, resultCleanupErr, requestCleanupErr))`. Result cleanup: lifetime при его наличии, иначе response.Body; **не оба**, если lifetime является canonical owner. Обрабатывать partial result + error. Не drain произвольный body при cleanup. Не превращать cleanup error в success. Request body должен закрыться и при early canceled context или middleware short-circuit, даже если leaf ни разу не вызван. На success leaf может закрыть отправленное тело сам, а combined returned Body.Close из шага 3 обеспечивает fallback для входного тела; нельзя считать наличие success доказательством передачи именно входного body leaf transport. Не закрывать активный upload немедленно при получении headers.
> 6. net/http status mapping: любой завершённый HTTP status сам по себе не transport error. Для существующего `NewRouteHandler`, возвращающего `*StatusError` с Response и Lifetime, adapter должен вернуть эту Response с nil error и передать lifetime в Body.Close. Добавить узкий helper распознавания **единственной status-причины**, разрешающий single `%w` wrapping. Не использовать один `errors.As` и молча поглощать `errors.Join(statusErr, context.Canceled/cleanupErr)`: другие причины должны сохранить failure. Некорректный StatusError без Response — error + cleanup. Если handler даёт противоречивые payload/StatusError response, отказ с cleanup, а не произвольный выбор.
> 7. При нескольких реально разных ресурсах (например, conflicting error response vs payload) зафиксировать ownership в тесте: каждое принадлежащее результату тело освобождается, shared body/lifetime не закрывается дважды. Не писать global resource registry; корректные handler results должны иметь единственный canonical lifetime. Нарушение handler ownership не исправлять эвристикой по URL/статусу.
>
> Отдельно проверить loop/nested client mistake: example создаёт leaf client/transport и outer client с **разными** transport objects; нельзя передать outer client в его же `NewRouteHandler` (recursion). Telegram классификация transport failures и его retry policy остаются в Kosmify.
>
> ### Точные AAA tests
>
> `ext/http/roundtripper_test.go` (новый файл):
>
> - `TestRoundTripperPreservesRequest`: POST method, context value, headers, streaming body, caller fields unchanged; leaf invoked once и body Close once.
> - `TestRoundTripperShortCircuitClosesRequest`: rejecting middleware, canceled-before-invoke, nil handler; leaf 0, request Close 1; errors.Is сохраняет primary и sentinel Close error.
> - `TestRoundTripperRetainsLifetimeUntilBodyClose`: реальный `httptest.Server`, headers отправлены раньше body; body читается после return, child context не canceled до Close; два Close сохраняют одну cleanup и её ошибку.
> - `TestRoundTripperGetBodyClosesOriginalAndAttempt`: Arrange входное body A и `GetBody`, возвращающий другое body B с отдельными Close counters и sentinels; composition через настоящий `NewRouteHandler` и leaf transport. Act RoundTrip, затем returned Body.Close дважды. Assert leaf получил B, B закрыт leaf один раз, A закрыт fallback один раз, response owner закрыт один раз; Close error сохраняет `errors.Is` для request-A и response cleanup причин. До returned Close adapter не закрывает A на одних headers. Не требовать произвольную ошибку B.Close из net/http, если leaf её не возвращает.
> - `TestRoundTripperSuccessfulShortCircuitClosesRequest`: Arrange middleware возвращает successful response без leaf; варианты с response body и с допустимым nil body. Act RoundTrip, затем два Close ответа. Assert leaf 0, request body Close 1, response owner Close 1, оба cleanup sentinels доступны через errors.Is и repeated Close стабилен.
> - `TestRoundTripperEmptyBodyLifetime`: HEAD/204/zero length, nil body + nonzero length; проверить отсутствие утечки и непустой returned Body на допустимом ответе.
> - `TestRoundTripperAbandonedResult`: nil payload, partial response+error, lifetime nil/non-nil; счетчики и errors.Is. Проверить lifetime owns body — no double close.
> - `TestRoundTripperStatusError`: 429/500 возвращаются Response,nil; wrapped single StatusError так же; joined status+cancel/cleanup остаётся error. Outer `http.Client` не получает одновременно response+error и не теряет ownership.
> - `TestRoundTripperCancellation`: cancel до headers и после headers при blocked body read, bounded channels/httptest без sleeps; чтение завершается и Close освобождает ресурс.
> - `TestRoundTripperNoImplicitRetry`: POST transport error/500, ровно 1 dispatch. Repeated Close параллельно с другими Close под race (не обещать, что произвольный io.Reader поддерживает concurrent Read).
>
> Второе применение узкого API показать отдельным `net/http.Client` fixture (например, GET 500 + delayed-body). Это не новая продуктовая интеграция. Consumer regression — импорт публичного adapter в fixture с теми же checks, что Kosmify `handlerRoundTripper/requestOwnedBody/routeOwnedBody`.
>
> Команды (каждую запускать из указанного working directory):
>
> ```sh
> # working directory: routery/ext/http
> GOWORK=off go test -race -count=1 . -run 'TestRoundTripper'
> # working directory: routery
> make lint
> make test
> make test-integration
> make test-e2e
> ```
>
> Root `go test ./...` не покрывает отдельный модуль `ext/http`; Makefile уже проходит modules. Здесь команды предназначены будущему исполнителю, не объявлены выполненными.

## Критерии готовности

> ## Условия приёмки
>
> - [x] Контракт RoundTripper соблюдается: method/context/headers/body сохраняются, caller request не мутирует, request body закрывается и при short-circuit/rejection.
> - [x] На success response body удерживает canonical lifetime до Close; освобождение выполняется ровно один раз, cleanup error доступна вызывающему. Его Close также закрывает оставшееся входное request body через once-wrapper: доказаны GetBody с отдельным attempt body и successful short-circuit без leaf, включая допустимый пустой response body.
> - [x] Покрыты nil payload, partial result + error, status mapping, cancellation до headers и при чтении body, rejected route; нет утечки ресурсов.
> - [x] HTTP fixtures с отложенными headers/body и повторным Close проходят с -race; нет неявных retry, особенно POST.
> - [x] Consumer fixture заменяет generic host adapter публичным API при сохранении всех текущих ownership/error regressions.
>
> ## Порядок работы и приёмка двумя субагентами
>
> Работа начинается с текущего git status, инструкций репозитория и проверки исходного finding: отчёт относится к Kosmify `2de8c9204f6108faaf06e2f329e0035e088c4003` и его pinned SDK. Локальный HEAD, remote основная ветка и опубликованный модуль могут различаться. Если уже исправлено, доказать это focused regression и версией, не переписывать работающий код. Чужие изменения не затрагивать.
>
> Использовать contract-first и AAA. Только перечисленный scope; не создавать новые framework, Python-инфраструктуру, feature registry, harness или обязательные зависимости между независимыми библиотеками. Статус проверки: PASS / FAIL / NOT RUN с командой и причиной. Наличие теста не считается успешным прогоном.
>
> Два независимых reviewer-субагента читают финальный diff, исходники и тесты сами:
>
> - **A — корректность:** воспроизведение, контракты, ошибки, cancellation/concurrency, регрессии. Для каждого критерия — verdict и evidence.
> - **B — интеграция и границы:** соответствие consumer-сценарию, совместимость, отсутствие обхода защит, лишних fallback/абстракций, достаточность документации и scope. Для каждого критерия — verdict и evidence.
>
> Приёмка только при APPROVE обоих на одном и том же финальном code SHA и выполненных обязательных проверках. Замечания с нарушением критериев исправить, спорные — разрешить по коду/тесту; после изменений повторить затронутые проверки и review обоими. NOT RUN обязательной проверки или необоснованное отклонение замечания не превращать в Done. Не менять критерии, чтобы получить APPROVE. Краткие результаты, оставшиеся неблокирующие замечания и фактические команды записать в этот документ; отдельная система отчётности не нужна.
>
> ## Результат для потребителя
>
> После двух APPROVE выполнить существующий release workflow из Makefile репозитория. Для обратно совместимого исправления — `make release-patch`, если эта цель поддерживается текущей инфраструктурой; для несовместимого изменения использовать предусмотренный репозиторием release path и явно описать break. Не обходить release checks ручной публикацией тегов. Несколько принятых задач одной библиотеки допустимо выпустить одним релизом.
>
> Проверить remote основную ветку на наличие fix, удалённые теги всех затронутых модулей, соответствие tag исходному коду, успешность необходимых CI jobs на правильном SHA и доступность модулей через `GOWORK=off go mod download -json` без local replace. Проверить module sums/origin и consumer fixture на опубликованных версиях. Релизный commit может отличаться только ожидаемыми version metadata; иной code diff требует повторной приёмки. Записать фактические module/version/source SHA/tag/CI evidence. До этой проверки статус «код принят, релиз не подтверждён», а зависимая очистка Kosmify заблокирована.
>
> ## Goal для запуска в корне репозитория
>
> ```text
> Выполни задачу .cursor/tasks/post-review-http-roundtripper.md полностью в её границах.
> Сначала прочитай задачу и локальные инструкции, проверь актуальный код и зависимости.
> Реализуй минимальное исправление, AAA-регрессии и необходимую документацию.
> Не меняй чужие изменения, prompt content или бизнес-политику вне scope.
> Запусти предусмотренные задачей проверки и существующие проверки репозитория.
> Создай двух независимых reviewer-субагентов A и B с ролями из задачи.
> Каждый должен самостоятельно прочитать код и проверить условия приёмки.
> Исправь подтверждённые замечания; добейся APPROVE обоих на одном final code SHA.
> Обязательный NOT RUN или неподтверждённый dependency release означает, что задача не завершена.
> Выпусти через существующий make release path и проверь remote source, tags, CI и скачиваемые модули по разделу «Результат для потребителя».
> Не объявляй опубликованным код по одному наличию локального тега.
> Запиши в задачу фактические SHA, команды/результаты, verdict обоих reviewers и итоговый статус.
> Если есть блокер, опиши его точно; не закрывай задачу формальным PASS.
> ```
>
>
> ## Фактическое выполнение 2026-10-11
>
> - Исходный tracked/index status чистый; local HEAD и remote main `3edd60853de4e1eddfbe3ae4ff11458b5055b10b`. Дополнительных локальных AGENTS.md в корне/родителях/ext/http/.cursor не найдено; применены инструкции пользователя. Kosmify audit HEAD подтверждён: `2de8c9204f6108faaf06e2f329e0035e088c4003`; прочитаны consumer adapter и ownership regressions без изменения consumer.
> - Опубликованный ext/http `v0.7.1` скачан через `GOWORK=off go mod download -json github.com/skosovsky/routery/ext/http@v0.7.1`: PASS, Origin SHA `01a1f995eef536c7acffbae5a8754a093819f51d`, tag `ext/http/v0.7.1`; reverse API отсутствует. Sum `h1:SVHN/sgpKjwhYBFRnFY3WfyTRhUkZQBhQ7vUAFBvIcw=`, GoModSum `h1:Z555gRAfAV2rS1N8yLaXsAD4G09xEokVXFOWLbp5ZuM=`. Новых dependencies нет.
> - Реализация: публичный NewRoundTripper, существующие Lifetime/ownedBody, explicit status-tree recognition, canonical cleanup + original request fallback. AAA external-package regressions и второй net/http consumer fixture GET 500/delayed body; example с отдельными leaf/outer transports. Документация обновлена только в ext/http/doc.go и docs/adapter-replay-contracts.md; prompt content, business policy и чужие изменения не затронуты.
> - Первый code SHA `bd0199b679f975b6486133ab113dac677f339609`: A и B независимо REQUEST_CHANGES — wrapper скрывал http.NoBody от cloneForAttempt. Finding исправлен, POST/GET composition regression добавлена.
> - Final code/source SHA: `1b167e69d9bb1c4d04b3db306393e94ba22484ed`. Подписан настроенным SSH/Secretive ключом; пользователь подтвердил системные запросы подписи. Tracked tree чистый.
> - B: APPROVE на `1b167e69d9bb1c4d04b3db306393e94ba22484ed`; сам прочитал код/consumer/diff и прогнал focused race на этом SHA (PASS, 1.512s). Все code acceptance criteria PASS, открытых findings нет.
> - A: APPROVE на `1b167e69d9bb1c4d04b3db306393e94ba22484ed`; сам прочитал задачу/исходники/diff и прогнал focused race на final SHA (PASS, exit 0, 1.239s). Все code acceptance criteria PASS, открытых findings нет.
>
> | Проверка | Результат | Evidence |
> | --- | --- | --- |
> | ext/http: GOWORK=off go test -race -count=1 . -run 'TestRoundTripper' | PASS | После NoBody fix 1.530s; независимый B на final SHA 1.512s |
> | ext/http: GOWORK=off golangci-lint run --allow-serial-runners ./... | PASS | 0 issues после final test lint correction |
> | root: make lint | PASS | Все 9 modules, exit 0; /tmp/routery-roundtripper-final-lint.log |
> | root: make test | PASS, включая final повтор (exit 0) | /tmp/routery-roundtripper-test.log; /tmp/routery-roundtripper-final-test.log |
> | root: make test-integration | PASS | Все modules, exit 0; /tmp/routery-roundtripper-test-integration.log; final source повторён release gate (PASS) |
> | root: make test-e2e | PASS | Все modules, exit 0; /tmp/routery-roundtripper-test-e2e.log; final source повторён release gate (PASS) |
>
> Начальные sandbox-only обращения к глобальному Go cache завершались FAIL (operation not permitted); те же необходимые проверки успешно повторены с разрешённым escalation. Это не замена проверок на NOT RUN. На момент первоначальной записи релиз ещё не был подтверждён; актуальный статус и publication/consumer evidence приведены ниже.
>
> - Release command: root `make release-patch RELEASE_SOURCE=1b167e69d9bb1c4d04b3db306393e94ba22484ed`; запущена подготовка через существующий workflow; лог `/tmp/routery-roundtripper-release.log`.
>
> - Release preparation на final source: PASS все четыре gates во всех 9 modules (`make lint`, `make test`, `make test-integration`, `make test-e2e`), команды реально выполнены в isolated checkout. Candidate `a6dcbcce3cffd8827060b3ac0e80dbcd35a02905`, версия `v0.7.2`; parent равен final source; diff содержит только 8 ext/*/go.mod: require routery v0.7.2 и удаление development replace. Code diff отсутствует.
> - Первый `make release-patch ...`: FAIL до publication prompt из-за временной SSH-agent ошибки `sign_and_send_pubkey ... communication with agent failed`, `Permission denied (publickey)` во время remote observe. Saved phase prepared/status unknown. Повторный read-only `git ls-remote origin refs/heads/main refs/tags/v0.7.2` успешен: main ещё baseline, tag отсутствует. Recovery проводится штатными make release-inspect/release-resume без ручных тегов.
>
> ### Publication и consumer evidence
>
> - `make release-inspect`: PASS, same source/candidate/version, status none после восстановления SSH. `make release-resume`: PASS exit 0, exact refs подтверждены в prompt, штатный atomic push. Remote main `1b167e69d9bb1c4d04b3db306393e94ba22484ed`; 9 remote tags — `a6dcbcce3cffd8827060b3ac0e80dbcd35a02905`, status complete. Подтверждено независимым `git ls-remote --refs origin refs/heads/main refs/tags/v0.7.2 'refs/tags/ext/*/v0.7.2'` и GitHub API commits/main + git/ref/tags/ext/http/v0.7.2.
> - Из `/tmp/routery-roundtripper-published-consumer`, без go.work/local replace: `GOWORK=off go mod download -json github.com/skosovsky/routery@v0.7.2 github.com/skosovsky/routery/ext/grpc@v0.7.2 github.com/skosovsky/routery/ext/http@v0.7.2 github.com/skosovsky/routery/ext/kafka@v0.7.2 github.com/skosovsky/routery/ext/mongo@v0.7.2 github.com/skosovsky/routery/ext/otel@v0.7.2 github.com/skosovsky/routery/ext/redis@v0.7.2 github.com/skosovsky/routery/ext/s3@v0.7.2 github.com/skosovsky/routery/ext/sql@v0.7.2`: PASS exit 0. JSON `/tmp/routery-roundtripper-downloads.json`; все Origin.Hash равны candidate SHA, все Ref соответствуют exact remote tags, все manifests без replace. HTTP adapter/tests/example/doc из скачанного модуля byte-for-byte равны final source.
> - Consumer fixture: скопирован external-package `ext/http/roundtripper_test.go`; go.mod содержит только root/ext/http v0.7.2 без replace. `GOWORK=off go mod tidy`: PASS; `GOWORK=off go mod verify`: PASS (all modules verified); `GOWORK=off go test -race -count=1 . -run TestRoundTripper`: PASS (1.556s). `GOWORK=off go list -m -json all` записан в `/tmp/routery-roundtripper-consumer-modules.json` для подтверждения реальных dependency versions.
> - CI запущен на exact final source SHA: [run 38117730446](https://github.com/skosovsky/routery/actions/runs/38117730446), job check `114405904738`; SUCCESS, все четыре обязательных steps SUCCESS на exact source SHA. Отдельного tag-run на candidate нет (`gh run list --commit a6dcbcce3cffd8827060b3ac0e80dbcd35a02905` → []): штатный atomic release публикует 9 tags; GitHub не создаёт tag events при push более трёх тегов ([официальные docs](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#push)). Необходимый CI check выполняется на принятом source SHA; release candidate отличается лишь проверенными manifests. Это не заявление о выполненном tag CI.
>
> Все модули ниже — `v0.7.2`, Origin.Hash `a6dcbcce3cffd8827060b3ac0e80dbcd35a02905`, Origin.URL `https://github.com/skosovsky/routery`:
>
> | Module | Origin.Ref | Sum | GoModSum |
> | --- | --- | --- | --- |
> | `github.com/skosovsky/routery` | `refs/tags/v0.7.2` | `h1:MxJl+6FKUVEZrbwsW4Qzt2ELGnc3T+Y/Kcz3N2mHEWU=` | `h1:k5/hr6oESzY0ctJAOuvU3iuRBloi90cwnWCqPjqDM7s=` |
> | `github.com/skosovsky/routery/ext/grpc` | `refs/tags/ext/grpc/v0.7.2` | `h1:lH0F7Nm/XbgQ/AxJGtVVN50alc3KOXjqtL8DxrMYVJE=` | `h1:IJSQL4EnR9PVgB3bhQr/5EKui/M9UFhC5PeYRpjPTMs=` |
> | `github.com/skosovsky/routery/ext/http` | `refs/tags/ext/http/v0.7.2` | `h1:7+VfNHpJ4xbgFy0l+I6mTSPDP43PO3OjwdkzCUENHlc=` | `h1:Ow9bHSiHOPj/RWzaYxcKBs0s23P8JtJYlPCoeFMFJYI=` |
> | `github.com/skosovsky/routery/ext/kafka` | `refs/tags/ext/kafka/v0.7.2` | `h1:KVEcKKfXqcybWyfMS3CXvv7bCZs6CYc9MPFMZpZC2YM=` | `h1:CHUPSxEoUmqK78du9VHo7C6pdxGQC1LbqgajHjAN3mg=` |
> | `github.com/skosovsky/routery/ext/mongo` | `refs/tags/ext/mongo/v0.7.2` | `h1:EeYXINRFQ5ikIA4vHSchreBaMDUH3J712Jqp1R0uR+s=` | `h1:CL2/BbY310TbujYu+vq5FP8zhDvQ9qvHuSJSqWmjDYY=` |
> | `github.com/skosovsky/routery/ext/otel` | `refs/tags/ext/otel/v0.7.2` | `h1:GZS0P3SNnCjyPhDLCgE+rSsWOG9ZmYbPTG+Idv4EKfg=` | `h1:15oEO5yuUZh4mN1TDOU/syuzGUuag8dEFXDt6ng1gRw=` |
> | `github.com/skosovsky/routery/ext/redis` | `refs/tags/ext/redis/v0.7.2` | `h1:PfZ+T+ug39rvqilRRCYBK0GIPgk7ojuI8AuSDbuaWSY=` | `h1:bQ0J1c2H2hSY++XPNXKc9XGjA18Z9PN5PwZt9KkSA7g=` |
> | `github.com/skosovsky/routery/ext/s3` | `refs/tags/ext/s3/v0.7.2` | `h1:qUINcfddLq7YJ/JRdDlWvjYPUSmSL4mt9LwHzHlmeIU=` | `h1:5RpmLAtNKTvki0Flb4ZmwNq0yn0LvRVBQJ8xm+wC41c=` |
> | `github.com/skosovsky/routery/ext/sql` | `refs/tags/ext/sql/v0.7.2` | `h1:VISQuYGpj5y12pfMdTpeLYtX6ocISgrYBQED1MA8x3E=` | `h1:oidbaZCZ/ARTnsfKtSROLFRXLVM6iciefpXA7gyTRgI=` |
>
> - Дополнительная проверка опубликованного HTTP модуля: из consumer directory `GOWORK=off go test -race -count=1 github.com/skosovsky/routery/ext/http` — PASS, exit 0 (1.549s), все existing HTTP tests. Consumer module graph проверен: ровно fixture main + root/ext/http v0.7.2; Replace отсутствует.
>
>
> ### Итоговая приёмка
>
> - Final code/source SHA: `1b167e69d9bb1c4d04b3db306393e94ba22484ed` — **A APPROVE / B APPROVE**. Reviewer A independent focused race PASS 1.239s; B PASS 1.512s. Код после этих verdict не менялся.
> - Release candidate/tag SHA: `a6dcbcce3cffd8827060b3ac0e80dbcd35a02905`, версия всех 9 модулей `v0.7.2`. Source → candidate: только ожидаемые metadata changes в 8 go.mod, code diff отсутствует. Remote source/tag соответствие подтверждено; скачанный HTTP код и регрессии совпадают с source побайтно.
> - Необходимый CI: `gh run view 38117730446 --repo skosovsky/routery --json status,conclusion,headSha,jobs,url` — **PASS**, completed/success; headSha exact final source, check job `114405904738` success. Lint, Unit tests, Integration tests, End-to-end tests — каждый success. [Run](https://github.com/skosovsky/routery/actions/runs/38117730446), [job](https://github.com/skosovsky/routery/actions/runs/38117730446/job/114405904738). JSON evidence `/tmp/routery-roundtripper-ci.json`.
> - B дополнительно независимо проверил release evidence: remote refs всех 9 modules, metadata-only diff, Origin.Hash/Ref/sums/no replace и совпадение скачанных HTTP files. Published consumer `GOWORK=off go mod verify` PASS и `GOCACHE=/tmp/routery-review-b-cache GOWORK=off go test -race -count=1 . -run TestRoundTripper` PASS (1.334s). Дополнительный verdict B release evidence **APPROVE**, открытых blockers нет. Source CI на approved SHA достаточен по условиям задачи; отдельный tag-run не объявляется выполненным (причина отсутствия документирована выше).
> - `make release-finish` — **PASS**, exit 0; запись архивирована штатно в `.git/library-releases/history/v0.7.2-a6dcbcce3cffd8827060b3ac0e80dbcd35a02905-shell`, active отсутствует.
> - Final local HEAD exact source, `git status --short` пуст. Task markdown сохранён по исходному пути (он исключён глобальной Git ignore-конфигурацией, поэтому не добавлен принудительно в source commit).
> - Итог: **DONE / PASS**. Все обязательные проверки выполнены; неподтверждённых dependency releases и обязательных NOT RUN нет. Первые FAIL из-за cache/SSH и исправленный review finding отражены выше; повторные прогоны/штатное восстановление PASS. Зависимая транспортная очистка Kosmify разблокирована для использования `github.com/skosovsky/routery/ext/http v0.7.2`; продуктовый wiring в этой задаче не менялся.

## Заметки

[Связанная ревизия 1b167e6](https://github.com/skosovsky/routery/commit/1b167e69d9bb1c4d04b3db306393e94ba22484ed). Историческое задание из `.cursor/tasks/post-review-http-roundtripper.md`. [Правила переноса](../history/task-sources/index.md).
