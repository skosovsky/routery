---
id: 0009
title: "Политики выбора и безопасного исполнения маршрутов"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Политики выбора и безопасного исполнения маршрутов

## Зачем

> Источник: [GitHub issue #3](https://github.com/skosovsky/routery/issues/3).
> Охват: RTR-001, RTR-002, RTR-003, RTR-004 и подтверждённые критические ошибки текущей реализации.
> Статус: требования к реализации; наличие этого документа не означает готовность API или прохождение приёмки.
>
> ## 1. Проверенная основа и точный delta
>
> Перед составлением ТЗ прочитаны текущие routing/resilience primitives, bindings, snapshots, registry, decision tables, HTTP-адаптер и stream interceptor, а также относящиеся к ним тесты. Локальный HEAD совпал с исходным snapshot issue. Перед реализацией повторно проверить изменения кода.
>
> | Область | Что уже есть в коде | Что требуется добавить |
> |---|---|---|
> | Typed dispatch | `route_handler.go`, `outcome.go`, `route_match.go`, `sink.go`: request/result generics, явный RouteCall, metadata и optional sink | Композицию новых контрактов с существующим результатом; отдельные доменные enum в core не нужны |
> | Выбор | `smart.go:121`: WeightBasedRouter выбирает по одному int threshold; `decision_table.go:97`: ordered cases; `route_table.go:487`: decision routes | Eligibility перед ranking, причины исключения кандидатов, явная актуальность входных данных |
> | Retry/fallback | `routers.go:12,33,120`, `smart.go:16`: predicate по error, request, context; локальный backoff/jitter | Phase/outcome/replay contract, attempt limits/identity, not-before, scope cooldown |
> | Конкурентное исполнение | `smart.go:49,87`: FirstCompleted немедленно запускает все handlers; выигрывает terminal payload с nil error | Opt-in accepted-result policy, лимит веток, разрешение дублирования, accounting и lifecycle каждой ветки |
> | Admission | `bulkhead.go:6`: локальный семафор на длительность вызова handler; `circuit_breaker.go:24`: защита от ошибок | Optional reservation port для общей квоты; семафор не заменяет атомарную quota reservation |
> | Binding/freshness | `binding.go:8,45,80`: typed binding, snapshot и caller freshness validator; `registry.go:164,241`: атомарная публикация snapshot | Required/preferred affinity поверх этих primitives, без второго registry или session store |
> | Fingerprint | `router.go:27`, `route_table.go:208`: fingerprint топологии; `snapshot.go:10`: generic state | Явные caller-supplied fingerprints/epochs для descriptors, policy, quality и совместимости state; topology hash этого не доказывает |
> | Transport boundaries | `ext/http/executor.go:124,211`: replay preparation и body-aware timeout; `ext/http/retry_policy.go:31`: retry predicate; `ext/grpc/interceptor.go:44`: retry только открытия stream | Нормализация provider events/hints на границе адаптера; получение headers или stream handle не означает terminal completion |
>
> Существующие primitives использовать повторно. Если требование покрывается композицией, результатом должны быть adapter, example и executable conformance fixtures, а не ещё один движок маршрутизации.

## Что сделать

> ## 2. Архитектурный контракт и clear break
>
> 1. Routery остаётся универсальной библиотекой routing/resilience. Generic core работает с caller-owned request, payload, candidate descriptors, reason, binding и units. Предметные capability, model, quota и continuation данные допускаются только в opt-in контрактах/адаптерах.
> 2. Корневой модуль не получает внешних зависимостей. SDK-specific integration при необходимости изолировать в отдельном extension module. Использование базовой маршрутизации не требует model adapter, quota backend, telemetry или журналирования.
> 3. **Обратную совместимость не сохранять.** Разрешено менять сигнатуры, типы и поведение публичного API, когда это упрощает контракт или исправляет дефект. Удалять заменённые legacy paths, aliases и compatibility shims. Opt-in определяет область применения механизма, а не обещание сохранить прежнюю сигнатуру.
> 4. Сохранить возможности существующих primitives, но не их ошибочное поведение. Указания issue о неизменности API не являются ограничением этой задачи: приоритет имеет clear break пользователя.
> 5. Сначала описать публичные inputs/results/state/errors/invariants, ownership и middleware ordering, затем добавить executable contract fixtures и реализацию. Имена новых типов выбрать при проектировании; не выдавать набросок за существующий API.
> 6. Данные маршрутизации и attempt state передавать явно. Context предназначен для cancellation/deadline, не для metadata, recorder, binding или reservation.
> 7. Ожидаемые no-eligible, denied, defer, affinity-unavailable и stop являются typed outcomes. Invalid config/event/identity, backend failure и ошибки callback имеют отдельный error contract. Не смешивать route action, attempt decision, remote outcome и quota settlement.
> 8. Host владеет policy, credentials, descriptors, pricing, quality measurements, persistent state, атомарным quota backend и разрешением внешних эффектов. Routery проверяет переданные ограничения, но не устанавливает юридические правила, не выдаёт approval и не реализует ledger.
> 9. Диагностика возвращает bounded typed reasons и безопасные ссылки. Секреты, opaque state, полный request/prompt и высококардинальные значения автоматически не публиковать. Observer необязателен и не является источником истины для admission.
> 10. Generic snapshot не делает произвольные maps/pointers immutable. Зафиксировать ownership/copy/freeze contract для caller-owned данных. Binding freshness должна включать значимые fingerprints/epochs, а не только topology hash.
> 11. Добавить два независимых примера с различными пользовательскими типами: model execution и обычная внешняя операция. Базовый сценарий должен работать без потоков, внешнего storage и наблюдаемости.
>
> ## 3. RTR-001 — Eligibility и объяснимый выбор
>
> Условие применения: несколько кандидатов с различающимися capabilities или целевыми показателями. Это условный P2, а не обязательный release gate для любого использования routery.
>
> ### Контракт и поведение
>
> - Вход: caller-owned request projection, required capabilities/constraints, candidate identities и immutable descriptors, их fingerprints/epochs, policy identity, deadline, допустимые fallback rules, optional estimates.
> - В model adapter ограничения включают context window, modalities, tools/schema/structured output, caller-declared residency и допустимую обработку/хранение данных. Core не интерпретирует эти предметные поля.
> - Сначала исключать кандидатов по hard constraints; неизвестная capability не считается поддержанной. Затем применять caller ranking только к допустимым кандидатам. Fallback проходит те же hard constraints; ослабление возможно лишь через новую явную policy.
> - Выход: typed route binding либо no-eligible outcome; bounded причины отклонения/выбора и ссылки на candidate/policy snapshot. No-eligible не маскировать под provider failure.
> - Оценки cost/latency/quality предоставляет host. Стоимость содержит единицы, валюту при необходимости, provenance и актуальность; она не является гарантированной ценой. Quality относится к заданию и конкретному измерению, а не объявляется безусловным свойством кандидата.
> - Для latency различать время первого фрагмента, интервал между фрагментами, время полного ответа и throughput. Metadata включает percentile, окно измерения, sample count и cold/warm-cache режим. Предпочтительный SLO не равен deadline guarantee; heuristic weight не равен измеренному quality.
> - Required quality floor проверяется отдельно: missing/stale score не становится проходным значением. Для optional estimates явно задать default/ignore/reject policy.
> - Deterministic policy на одинаковых snapshots/input и зафиксированном времени даёт тот же выбор; random policy фиксирует seed/selection identity. Health приходит извне либо через существующий breaker.
> - Ошибки: invalid constraints, stale mandatory descriptor, неподдерживаемая policy identity, unavailable required estimate source. Между selection и dispatch вызывать freshness validator: reject либо явный reselect, без тихой подмены binding.
>
> ### Acceptance criteria — AAA
>
> 1. Arrange: дешёвый кандидат не поддерживает required schema, дорогой поддерживает. Act: selection. Assert: выбран совместимый, причина исключения дешёвого доступна.
> 2. Arrange: все кандидаты несовместимы. Act: selection + dispatch. Assert: no-eligible, число внешних вызовов равно нулю.
> 3. Arrange: descriptor изменился после выбора. Act: dispatch с сохранённым binding. Assert: reject либо reselect по объявленной policy.
> 4. Arrange: обязательный quality floor, score отсутствует или просрочен. Act: selection. Assert: кандидат не проходит молча.
> 5. Arrange: preference/cost выгодны, но нарушен hard residency/capability constraint. Act: ranking/fallback. Assert: несовместимый кандидат не вызывается.
> 6. Arrange: одинаковые immutable inputs, clock и seed. Act: повторить selection. Assert: тот же binding/reasons; diagnostics не содержат secrets.
>
> Миграция: заменить ручное смешивание фильтров и ranking на eligibility → ranking → binding; descriptors/оценки и их актуальность оставить на стороне caller. Threshold routing остаётся допустимым простым сценарием.
>
> ## 4. RTR-002 — Фазы, outcome, retries, scheduling и конкурентные attempts
>
> Условие применения: приложение повторяет/переключает streaming-вызовы. При этом условии P1. Начальная поставка: один provider boundary, отказ до dispatch, partial output, unknown outcome и cancellation. Scheduling и safe race profile ниже не вычёркивать из backlog при выделении MVP.
>
> ### 4.1. Lifecycle и решения
>
> - Вход: logical operation ID, уникальный physical attempt ID, typed failure class, execution phase, отдельный committed-to-consumer signal, remote outcome certainty, retry hint, remaining deadline, attempt budget и explicit replay/idempotency/reconciliation capabilities.
> - Различать фазы до dispatch, dispatch начат, stream открыт и terminal completion. Committed output — отдельный монотонный факт доставки: buffered provider chunks ещё не означают внешний выпуск; terminal failure может наступить без видимого output. Не требовать, чтобы любая попытка прошла все фазы.
> - Remote outcome: not-executed, completed, unknown. Не выводить outcome solely из local error, отсутствия output, cancellation или status code.
> - Выход coordinator: typed retry/fallback/stop/reconcile/defer, bounded reason, delay/not-before, выбранный eligible binding при необходимости и terminal attempt metadata. Defer означает возврат управления host, а не создание фонового scheduler.
> - Invalid transitions, неверная/повторно использованная identity и неизвестная обязательная phase отклоняются до нового dispatch. Deadline/budget exhaustion возвращаются как остановка с явной причиной; cancellation сохраняет доступность context error.
> - По умолчанию после committed output нет прозрачного retry/fallback. Новый ответ требует явного host reset/continuation protocol. Даже при удержанном output повтор требует проверки unknown outcome, side effects и replay permission.
> - Unknown не означает отсутствие расхода/эффекта. Default — stop/reconcile; явный повтор разрешён только по caller policy с учётом idempotency и duplicate-cost risk. Routery не одобряет повтор внешнего действия.
> - Внутрипроцессное состояние coordinator изолировано по operation/attempt, конкурентные callbacks синхронизированы. Durable journal/reconciliation выполняет host; учитывать позднее завершение после cancellation.
> - Один слой владеет retry policy. Nested retries отключаются, учитываются в physical attempt budget либо явно отмечаются как недоступные наблюдению; точный accounting в последнем случае не обещать.
> - Cancellation проверять перед первоначальным dispatch, перед каждым повтором/fallback, после ожидания и перед каждой конкурентной веткой. Это не отменяет уже начавшуюся remote operation.
> - Обозначить владельца stream lifetime: возврат handle не означает завершение потока. Новый контракт должен сохранять metadata partial/unknown, даже если текущие wrappers преобразуют ошибку в AbortResult без payload.
>
> ### 4.2. Not-before и scope cooldown
>
> Provider adapter нормализует Retry-After/reset в timestamp с source/clock metadata. Core принимает время и caller-defined scope, без transport-specific типов. Schedule использует более позднее из local backoff и valid not-before; jitter не может сдвинуть старт раньше hint. Учесть overflow, прошлое время и clock uncertainty; invalid hint обрабатывать объявленной reject/ignore-with-reason policy.
>
> Если допустимое начало не помещается в deadline, вернуть stop/defer, не retry через укороченную задержку и не reconcile только из-за нехватки времени. Hint не предоставляет replay permission. Cooldown принадлежит явному account/deployment scope: один rate-limit не блокирует независимые scopes и не автоматически переводит все breakers в open.
>
> ### 4.3. Safe race profile
>
> - Существующий FirstCompleted — немедленная гонка за terminal payload, не доказательство корректности результата.
> - Opt-in profile требует explicit replay/duplicate-cost permission, max concurrent attempts, общий attempt budget и отдельную reservation каждой ветки при quota policy. Если общего backend ещё нет, использовать caller admission port; не объявлять фиктивную distributed guarantee.
> - Winner определяется caller accepted-completion predicate. HTTP success, stream handle или первый фрагмент не равны accepted result. Пока winner не принят, output веток не смешивается и наружу не выпускается.
> - Full-result validation использует caller-owned buffering/validation. Возможность раннего принятия stream и её границы задаются отдельным контрактом; core не буферизует неограниченный поток автоматически.
> - Losers получают cooperative cancel, их handles освобождаются через explicit owner/cleanup callback, usage и unknown outcome сохраняются для settlement. Cancel loser не означает zero cost. Winner lifetime не должен отменяться вместе с losers до завершения/закрытия его stream.
> - Для remote effects и активных внешних действий конкурентное дублирование по умолчанию запрещено; требуется отдельный доказанный replay contract.
> - Delayed hedging отложен до измерений latency; не реализовывать его автоматически в MVP.
>
> ### Acceptance criteria — AAA
>
> 1. Arrange: replayable failure до dispatch. Act: retry. Assert: тот же operation ID, новый attempt ID, budget уменьшен.
> 2. Arrange: consumer получил delta, затем timeout. Act: default policy. Assert: второго stream нет; partial и неизвестность outcome доступны host.
> 3. Arrange: соединение оборвано после отправки. Act: policy без replay permission. Assert: stop/reconcile, никакого not-executed по догадке.
> 4. Arrange: chunks удержаны delivery buffer. Act: failure. Assert: committed=false, но retry запрещён без проверки replay/effects/outcome.
> 5. Arrange: cancellation во время backoff и отдельно при нулевой задержке. Act: продолжить orchestration. Assert: новая попытка/fallback не вызывается.
> 6. Arrange: not-before через 30 секунд, deadline через 5. Act: schedule. Assert: stop/defer, provider не вызван через 5 секунд.
> 7. Arrange: invalid hint либо limit scope A. Act: schedule для A и B. Assert: объявленная invalid-hint policy; unrelated B не блокируется.
> 8. Arrange: invalid phase transition/attempt identity или исчерпанный budget. Act: submit event/decision. Assert: typed failure/stop, нового dispatch нет.
> 9. Arrange: первая ветка дала invalid result, вторая accepted. Act: safe race. Assert: выбран второй результат; invalid output не выпущен, у обеих веток отдельные attempts/accounting.
> 10. Arrange: нет duplicate permission либо reservation denied. Act: race. Assert: запрещённая ветка не запускается; concurrent limit соблюдён.
> 11. Arrange: loser отменён, terminal usage отсутствует. Act: завершить operation. Assert: unknown/pending сохраняется, ресурсы освобождены, winner stream пригоден до собственного completion/close.
> 12. Arrange: повторная доставка lifecycle event или поздний terminal event. Act: coordinator + settlement. Assert: нет двойного dispatch/settlement; outcome не теряется.
>
> Миграция: перенести фазовые флаги в explicit metadata; объявить delivery commit boundary, владельца retry, попыток и stream resources; для partial/unknown добавить обработку stop/reconcile/reset; подключить normalized hints и при необходимости accepted-result policy.
>
> ## 5. RTR-003 — Quota admission и reservation port
>
> Условие применения: параллельные вызовы конкурируют за общий provider/tenant limit; подтверждена потребность и выбран host backend. Условный P2. Без этого использовать существующие concurrency limits и локальные budgets, не строить распределённую инфраструктуру ради адаптера.
>
> ### Контракт и инварианты
>
> - Reserve получает trusted scope, operation/attempt identity, estimated units, policy/limit fingerprint и deadline. Результат: admitted + opaque handle либо typed denied/defer + reason/optional retry time.
> - Commit получает handle, settlement identity, actual usage и completeness marker. Release получает handle, settlement identity и доказанный reason отсутствия расхода. Незавершённый/неизвестный расход переводится в pending reconciliation.
> - Состояния: reserved, committed, released, pending reconciliation. Допустимые переходы, дубликаты и конфликты определены в контракте; pending не финализирует расход до подтверждения host.
> - Units — caller-owned tokens/requests/concurrency или денежные единицы. Проверять несовместимость единиц; pricing, конвертация валют и тарифные справочники отсутствуют.
> - Повтор Reserve с тем же ключом не создаёт второй резерв. Commit/Release идемпотентны по settlement identity; оба не могут финализировать один расход. Конфликтующие повторные значения не silently overwrite прежний settlement.
> - Store, атомарность переходов, TTL, retention и consistency SLA предоставляет host. Потерянный network acknowledgement отличается от definitive denial; повторять с той же identity, не создавать резерв под новым ID.
> - Timeout/cancel без terminal usage не вызывает автоматический Release. TTL не доказывает отсутствие provider usage. Host определяет удержание и reconciliation.
> - Actual usage выше estimate записывается как overage, включая уже состоявшийся расход. Политика дальнейшего admission принадлежит host; нельзя обрезать учтённое потребление до estimate.
> - Backend unavailable обрабатывается явно выбранной до dispatch fail-closed/open policy. Fail-open отмечает unreserved attempt и потерю гарантии квоты; неизвестный Reserve acknowledgement не маскировать под безопасное отсутствие reservation.
> - Ошибки: backend unavailable, conflict, incompatible units, expired/unknown handle. Observation не заменяет atomic admission.
>
> ### Порядок исполнения и приёмка
>
> Зафиксировать порядок: eligibility/required affinity → ranking/binding → freshness/cancel/deadline check → admission каждой physical attempt → dispatch → outcome/usage → settlement/reconciliation. Backoff не держит execution permit без явной причины. Для concurrency units срок удержания соответствует реальному stream lifecycle, а не возврату headers. Если admission получен, но dispatch не начался, освобождать резерв с доказанным not-executed reason.
>
> AAA:
>
> 1. Arrange: две reservations претендуют на последний объём. Act: concurrent Reserve на atomic fake. Assert: суммарный admitted usage не превышает лимит.
> 2. Arrange: Commit применён, ответ потерян. Act: повторить settlement. Assert: учёт один раз.
> 3. Arrange: stream cancelled без usage. Act: settlement. Assert: pending reconciliation, Release не вызван.
> 4. Arrange: Reserve denied/defer. Act: dispatch pipeline. Assert: внешних вызовов нет.
> 5. Arrange: повтор Reserve и конкурирующие Commit/Release. Act: обработать их. Assert: один резерв и единственная допустимая финализация, конфликт явно возвращён.
> 6. Arrange: usage выше estimate, expired handle или incomplete usage. Act: settlement. Assert: overage не скрыт, неизвестность не трактуется как нулевой расход.
> 7. Arrange: unavailable backend, разные заранее выбранные policies. Act: admission. Assert: fail-closed не вызывает provider; fail-open явно отмечен; неизвестный acknowledgement сохраняет identity.
> 8. Arrange: stream открыт, handler уже вернулся. Act: второй concurrent admission. Assert: первый concurrency reservation жив до completion/close.
>
> Миграция: подключить host backend через port, поставить reservation внутрь retry/race на каждую attempt, хранить opaque handles и settlement identities, передавать actual/completeness и обрабатывать pending. Не заменять существующие локальные счётчики без необходимости.
>
> ## 6. RTR-004 — Required continuation affinity и preferred cache affinity
>
> Условие применения: внешний state переносим не между всеми endpoints либо требуется cache locality. Условный P2; одна cache preference не повышает задачу до P1.
>
> ### Контракт и поведение
>
> - Вход: opaque affinity key, trusted tenant/credential scope reference без секрета, ограничения endpoint/model/state compatibility, strength required/preferred/none, expiry/invalidation fingerprint, optional cache estimate, candidate snapshot.
> - Для provider-bound continuation совместимость может зависеть от provider/account/region/model/state epoch. Одинаковое имя модели, token count или schema не доказывает переносимость.
> - Сначала hard eligibility + required affinity, затем soft cache preference/ranking. Quota, privacy constraints, cancellation и freshness affinity не обходятся.
> - Результат: existing typed binding с bounded reason affinity-preserved/cache-preference-bypassed/affinity-unavailable.
> - Недоступный required endpoint возвращает affinity-unavailable. Перенос/rebuild разрешается только отдельным callback/policy host, с повторной eligibility, новой physical attempt, lineage и отдельным accounting.
> - Недоступность preferred endpoint допускает любой eligible fallback с объяснением. Cache preference не обещает cache hit и не продлевает provider TTL.
> - Expired cache hint можно игнорировать по policy. Expired required state нельзя незаметно превратить в stateless request; unknown portability трактовать консервативно.
> - Ошибки: stale binding, unsupported compatibility, отсутствующий или несовпадающий required trusted scope. Чужой tenant descriptor отклонять до передачи state внешнему endpoint.
> - State хранит host или передаёт явным descriptor. Routery не создаёт sessions, distributed affinity store и не реконструирует историю. Provider state и credentials не попадают в diagnostics.
>
> ### Acceptance criteria — AAA
>
> 1. Arrange: continuation связан с account A; B здоров и использует ту же модель. Act: A недоступен. Assert: B не вызван, affinity-unavailable.
> 2. Arrange: A только cache-preferred; B eligible. Act: A недоступен. Assert: выбран B с cache-preference-bypassed.
> 3. Arrange: preferred A нарушает новый residency constraint. Act: selection. Assert: A исключён.
> 4. Arrange: descriptor tenant A передан в trusted scope B. Act: validate. Assert: ошибка до dispatch, state не передан provider.
> 5. Arrange: expired required descriptor и отдельно expired cache hint. Act: route. Assert: required не становится stateless; preference обрабатывается объявленной policy.
> 6. Arrange: host явно разрешил rebuild. Act: transform + reselect. Assert: новая eligibility проверка, attempt identity, lineage и отдельный usage; без разрешения преобразования нет.
>
> Миграция: передавать explicit required/preferred descriptor поверх существующего binding, валидировать scope/freshness перед dispatch, убрать fallback по одному только совпадению имени модели; history/rebuild оставить у caller.
>
> ## 7. Критические ошибки: независимый аудит
>
> Независимый субагент проверил core и HTTP-границу, выполнил штатные race tests и отдельные репродукции. Подтверждены три P1 ниже; это не утверждение об отсутствии иных ошибок во всех адаптерах.
>
> ### BUG-001 / P1 — Отмена stream победителя FirstCompleted
>
> **Код:** `smart.go:58–59,69,106–108`. Все ветки получают общий derived context; при выборе winner вызывается общий cancel, повторно — defer при возврате.
>
> **Воспроизведение:** HTTP server отправляет headers и задерживает body. Вызвать `FirstCompleted` даже с одним HTTP handler. Маршрутизация возвращает успешный response, но чтение body завершается `context.Canceled`, потому что возвращённый handle зависит от уже отменённого context. Это прерывает корректные streaming responses.
>
> **Исправление:** отдельный lifecycle каждой ветки; отменять losers, а ownership победителя передавать caller до completion/close. В generic API использовать explicit lifecycle hooks/owned result, не type assertions на HTTP response. Обычный value payload должен оставаться простым сценарием. Поздние результаты losers должны иметь cleanup; нельзя просто удалить cancel и оставить ресурсы без владельца. Родительская отмена продолжает действовать.
>
> **AAA:** Arrange: сервер flush headers, body удержан barrier, есть конкурентная loser branch. Act: принять winner, отпустить barrier, прочитать body. Assert: body прочитан полностью, winner context жив до completion/close, loser отменён, cleanup каждого ресурса ровно один раз. Проверить одну ветку, все ошибки, поздний loser result и parent cancellation.
>
> **Миграция:** caller закрывает/завершает owned streaming result через новый lifecycle contract; adapter связывает release с body/stream close. Нельзя полагаться на общий cancel при возврате FirstCompleted.
>
> ### BUG-002 / P1 — Конкурентное чтение и мутация исходного HTTP body
>
> **Код:** `ext/http/executor.go:129–173`. Вызовы cloneForAttempt читают request и одновременно materializeBody меняет его Body/GetBody/ContentLength, читает и закрывает общий исходный stream.
>
> **Воспроизведение:** один request с Body != nil и GetBody == nil передать в `FirstCompleted(leaf, leaf, leaf, leaf)`. Leaf — HTTP NewRouteHandler. Несколько веток читают один reader и изменяют один request. Отдельная репродукция с race detector выдаёт DATA RACE. Помимо гонки возможны пустые/обрезанные payloads и преждевременный Close reader.
>
> **Исправление:** явная подготовка replayable request до fan-out, однократное ограниченное чтение исходного body и immutable template; каждой attempt выдавать собственные request/body. Подготовка принадлежит HTTP adapter, core знает только generic request factory/ownership contract. При невозможности безопасной подготовки concurrency отклоняется до transport call. Сохранить bounded body size и обработку read error. Глобальный mutex на handler не является решением ownership.
>
> **AAA:** Arrange: общий исходный body без GetBody, несколько branches, read/close counters. Act: prepare + concurrent dispatch. Assert: race detector чист, original stream прочитан один раз, все отправленные тела содержат одинаковые полные байты, каждый owned reader закрыт по контракту ровно один раз. Отдельно: read error/превышение лимита → ноль отправок; готовый GetBody → отдельный reader на attempt.
>
> **Миграция:** готовить replayable request до параллельного запуска, перестать рассчитывать на lazy mutation общего request; передавать подготовленный template/factory новым API.
>
> ### BUG-003 / P1 — Повтор неидемпотентного POST/PATCH после 503
>
> **Код:** `ext/http/retry_policy.go:118–125`, в сочетании с `shouldRetryStatus` и RetryIf. Default policy разрешает POST/PATCH при 503, проверяя лишь техническую replayability тела.
>
> **Воспроизведение:** HTTP server фиксирует запись, затем отвечает 503; повтор отвечает успешно и фиксирует вторую запись. Один logical call через RetryIf с DefaultRetryPolicy приводит к двум committed writes. Сам status code не доказывает, что операция не выполнялась.
>
> **Исправление:** по умолчанию запретить повтор POST/PATCH при неизвестном outcome. Разрешать его лишь по explicit caller-owned безопасному replay/deduplication contract либо достоверному not-executed сигналу, совместно с replayable body. Наличие произвольного idempotency header не является доказательством поддержки дедупликации сервером. Обновить существующие tests/docs, которые закрепляют небезопасную policy.
>
> **AAA:** Arrange: POST и PATCH фиксируют side effect до 503. Act: default retry flow. Assert: одна запись/одна попытка; ошибка доступна, outcome не объявлен not-executed. Затем Arrange: явно задан проверяемый safe replay contract. Act: разрешённый повтор. Assert: logical effect один, попытки учтены отдельно; без replayable body повтор запрещён.
>
> **Миграция:** убрать ожидание автоматического retry POST/PATCH по одному 503; передавать явную replay policy и сведения об outcome. Этот safety break не скрывать compatibility flag с небезопасным default.
>
> ### BUG-004 / P2 — Cancellation обходится при RetryIf с нулевым backoff
>
> **Код:** `routers.go:130–146`: перед next нет проверки context; проверка cancellation находится только в sleepWithContext при положительной задержке.
>
> **Воспроизведение:** первая attempt отменяет context и возвращает обычную ошибку, permissive predicate возвращает true, attempts=3/backoff=0. Реально выполняются все три attempts. Это подтверждённый safety gap, не дополнительный P1: проявление зависит от пользовательского predicate.
>
> **Исправление/AAA:** интегрировать в §4 проверку cancellation независимо от predicate/backoff. Arrange: отмена до старта либо после первой ошибки. Act: retry/fallback с zero и nonzero backoff. Assert: соответственно ноль либо один вызов; subsequent admission/dispatch не происходят. Проверить также PredicateFallback. Уже запущенные remote operations не объявлять отменёнными только по context.
>
> ### Доказательства и пределы проверки
>
> - Штатный `go test -race ./... ./ext/http/...` прошёл. Эти тесты не ловят приведённые сценарии.
> - `go test -race -count=1 $TMPDIR/routery-critical-audit_test.go` прошёл: три теста намеренно подтверждают существующее ошибочное поведение BUG-001, BUG-003 и BUG-004, а не корректность реализации.
> - `go test -race -count=1 $TMPDIR/routery-http-race-audit_test.go` завершился FAIL с DATA RACE — ожидаемый результат репродукции BUG-002.
> - Файлы репродукций временные и не являются постоянным test suite. При реализации перенести соответствующие AAA regression tests в модули и изменить assertions на правильное поведение.
> - Предположение о гонке внутреннего decision cache не подтверждено через публичный API; в список дефектов не включено.
> - Production code при составлении этого ТЗ не изменялся. Полный lint/all-module release gate требуется от реализации, не объявляется уже пройденным.
>
> ## 8. Осознанно вне scope
>
> - Semantic response cache: близость embedding не доказывает эквивалентность ответа, policy, tools или scope. Нужны отдельные workload measurements и критерии.
> - Exact response cache возможен как optional provider middleware с caller-defined prompt/tool/schema/tenant fingerprints, TTL и invalidation. Его реализация не входит сюда. Provider prompt cache отличается от response cache; routery учитывает только locality/estimates.
> - Self-learning/bandit routing, training, exploration budgets и promotion требуют отдельных baseline evaluations. Caller ranking допускается без training loop.
> - Gateway/control plane, virtual keys, UI, deployment control, IAM, billing, финансовая отчётность, multi-currency accounting, persistent chat queues и обязательный recorder принадлежат приложению/инфраструктуре.
> - Иерархические лимиты выражаются scope/контрактом host quota backend; собственный ledger и отдельная экономическая библиотека не требуются.
> - Delayed hedging, восстановление stream из произвольного фрагмента, rollback effects и exactly-once remote execution не входят в MVP.

## Критерии готовности

> ## 9. Последовательность и общая приёмка
>
> 1. Зафиксировать решения по delivery commit boundary, failure classification, владельцу retry/attempt counter, stale estimates, cancellation accounting и требуемой атомарности quota store. До этого подготовить provider-neutral fixtures; неизвестные свойства не выдавать за гарантии.
> 2. Исправить подтверждённые критические дефекты. Начать RTR-002 с одной boundary и матрицы phase/outcome/cancel.
> 3. Добавить scheduling; безопасную race-композицию проверять с отдельным admission/settlement каждой ветки.
> 4. RTR-001/003/004 внедрять при выполнении условий начала. Для неактивированной карточки явно записать условие и причину отсрочки; это не отметка «реализовано».
> 5. Для каждой поставляемой карточки: public contract, implementation/composition, AAA tests, executable examples, migration notes и ссылка на доказательство приёмки.
> 6. `make lint` и `make test` проходят для всех модулей; существующий `make test` уже запускает race detector. Новые modules включены в обнаружение Makefile. Проверки времени/конкурентности используют управляемые clock/barriers, а не надежду на sleep.
> 7. Conformance fixtures покрывают обычные caller-owned операции без model SDK, agent loop, storage, telemetry и transcript. Distributed guarantees заявлять только в пределах проверенного backend contract.
> 8. Матрица покрытия issue: RTR-001 → §3, RTR-002 lifecycle/scheduling/race → §4, RTR-003 → §5, RTR-004 → §6, exclusions → §8, условия начала/открытые решения → §9, release/closeout → §10–11.
>
> ## 10. Релиз
>
> Новые публичные контракты, изменённая семантика retry/lifecycle и clear break — существенные изменения: `make release-break`.
>
> `make release-patch` допустим только для отдельно поставляемого несущественного исправления, которое не меняет публичный контракт или существенное поведение. Не использовать patch для маскировки breaking изменений. Здесь указаны команды для исполнителя; подготовка ТЗ не запускает релиз.
>
> ## 11. Closeout issue и сообщение авторам
>
> После завершения согласованного объёма закрыть issue #3, но только когда **по каждой из четырёх карточек** указаны реализация с проверенной приёмкой либо явное согласованное решение отложить/отклонить с причиной. Одно выполнение RTR-002 не закрывает roadmap. Если используются дочерние issues, добавить их ссылки. Критические находки закрыть доказательствами исправления либо явно зафиксировать отдельное согласованное решение.
>
> Авторам issue явно сообщить, что им изменить в своём коде:
>
> - для RTR-001: разделить eligibility и ranking, передать собственные descriptors/estimates, fingerprints и stale policy, обработать no-eligible;
> - для RTR-002: передавать phase/outcome/commit metadata; назначить владельца retry и attempt budget; нормализовать hints/scope; обработать partial/unknown/defer; подключить accepted-completion и explicit resource lifetime при race;
> - для RTR-003: реализовать/подключить atomic reservation port, резервировать каждую attempt, передавать usage/completeness и settlement identity, обрабатывать pending/overage;
> - для RTR-004: передавать required/preferred affinity и trusted scope, проверять freshness, запретить неразрешённый перенос continuation;
> - для исправлений: перечислить изменившиеся сигнатуры и поведение с примерами «было → стало», удалить устаревшие wrappers и не предлагать compatibility shims.
>
> В комментарии различать реализованные и отложенные карточки, указать фактически выполненные проверки и ограничения. Не обещать API, которого нет.

## Заметки

[Связанная ревизия b9a4777](https://github.com/skosovsky/routery/commit/b9a4777b683840ea4caa2851a9eae7a6706a51a0). Историческое задание из `.cursor/docs/task8.md`. [Правила переноса](../history/task-sources/index.md).
